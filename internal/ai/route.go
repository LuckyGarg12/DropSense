package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LuckyGarg12/dropsense/internal/pb"
	"github.com/LuckyGarg12/dropsense/internal/rules"
	"github.com/LuckyGarg12/dropsense/internal/syncer"
)

// Reuse legacy indexes without re-reading source files. A short transaction
// protects the cache from concurrent chunk replacement.
func (w Worker) document(ctx context.Context, id int64, model string) ([]byte, error) {
	tx, e := w.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var b []byte
	e = tx.QueryRow("SELECT vector FROM document_vectors WHERE source_file_id=? AND model=?", id, model).Scan(&b)
	if e == nil {
		return b, nil
	}
	if e != sql.ErrNoRows {
		return nil, e
	}
	rows, e := tx.Query("SELECT embedding FROM file_chunks WHERE source_file_id=? ORDER BY chunk_index", id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var mean accumulator
	for rows.Next() {
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		if e = mean.add(b, 1); e != nil {
			return nil, e
		}
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	b, e = mean.unit()
	if e != nil {
		return nil, e
	}
	if _, e = tx.Exec("INSERT OR REPLACE INTO document_vectors VALUES(?,?,?)", id, model, b); e != nil {
		return nil, e
	}
	return b, tx.Commit()
}

func (w Worker) profile(ctx context.Context, path, model string) (candidate, error) {
	c := candidate{path: path}
	key := filepath.ToSlash(path)
	var aliases string
	e := w.DB.QueryRowContext(ctx, "SELECT aliases,vector FROM route_profiles WHERE path=? AND model=?", key, model).Scan(&aliases, &c.vector)
	if e == sql.ErrNoRows {
		p, err := w.Client.GenerateFolderProfile(ctx, &pb.Query{Text: key})
		if err != nil {
			return c, err
		}
		if p.Vector.GetModel() != model {
			return c, fmt.Errorf("embedding model changed, rebuild index")
		}
		c.vector, err = Pack(p.Vector)
		if err != nil {
			return c, err
		}
		raw, err := json.Marshal(p.Aliases)
		if err != nil {
			return c, err
		}
		aliases = string(raw)
		_, e = w.DB.ExecContext(ctx, "INSERT OR REPLACE INTO route_profiles VALUES(?,?,?,?,?)", key, model, p.Description, aliases, c.vector)
	}
	if e != nil {
		return c, e
	}
	e = json.Unmarshal([]byte(aliases), &c.aliases)
	return c, e
}

// Only include direct placements. Exclude this document and unverified AI
// assignments so a file never supplies its own supporting evidence.
func (w Worker) similarity(ctx context.Context, c candidate, id int64, model string, doc []byte) (float64, error) {
	if !c.existing {
		return Cos(doc, c.vector), nil
	}
	dir := filepath.Join(w.View, c.path)
	rows, e := w.DB.QueryContext(ctx, `SELECT s.id,v.link_path,v.is_user_modified FROM source_files s JOIN virtual_links v ON v.source_file_id=s.id
 WHERE s.id<>? AND s.source_dir=? AND v.status='ACTIVE' AND s.ai_status='INDEXED' AND s.embedding_model=? AND
 (v.is_user_modified=1 OR (s.ai_confidence>=0.85 AND EXISTS(SELECT 1 FROM routing_decisions d WHERE d.source_file_id=s.id AND d.selected_path=v.link_path AND d.reason LIKE 'semantic v1%')))
 AND instr(v.link_path,?)=1 ORDER BY s.id`, id, w.Source, model, dir+string(filepath.Separator))
	if e != nil {
		return 0, e
	}
	defer rows.Close()
	var groups [2][]int64
	for rows.Next() {
		var k int64
		var path string
		var manual int
		if e = rows.Scan(&k, &path, &manual); e != nil {
			return 0, e
		}
		if filepath.Dir(path) == dir && len(groups[manual]) < 20 {
			groups[manual] = append(groups[manual], k)
		}
	}
	if e = rows.Err(); e != nil {
		return 0, e
	}
	var blended accumulator
	if e = blended.add(c.vector, .6); e != nil {
		return 0, e
	}
	for i, ids := range groups {
		if len(ids) == 0 {
			continue
		}
		var mean accumulator
		for _, k := range ids {
			b, err := w.document(ctx, k, model)
			if err != nil {
				return 0, err
			}
			if err = mean.add(b, 1); err != nil {
				return 0, err
			}
		}
		b, err := mean.unit()
		if err != nil {
			return 0, err
		}
		if err = blended.add(b, []float64{.1, .3}[i]); err != nil {
			return 0, err
		}
	}
	b, e := blended.unit()
	return Cos(doc, b), e
}

func (w Worker) route(ctx context.Context, j job) error {
	name := filepath.Base(j.path)
	keep := func(reason string) error {
		log.Printf("[AI KEEP] %s: %s", name, reason)
		if w.Preview {
			return nil
		}
		_, e := w.DB.Exec("UPDATE source_files SET route_pending=0 WHERE id=? AND sha256=? AND lease=?", j.id, j.sha, j.lease)
		return e
	}
	base := rules.Classify(j.path, j.mime)
	if base != "Documents" && base != "Images" {
		return keep("index only")
	}
	tree, e := syncer.Tree(w.View, base)
	if e != nil {
		return e
	}
	var tags, model string
	if e = w.DB.QueryRow("SELECT coalesce(ai_tags,''),embedding_model FROM source_files WHERE id=? AND sha256=?", j.id, j.sha).Scan(&tags, &model); e != nil {
		return e
	}
	doc, e := w.document(ctx, j.id, model)
	if e != nil {
		return e
	}
	input, e := json.Marshal(map[string]string{"title": strings.TrimSuffix(name, filepath.Ext(name)), "tags": tags, "summary": j.summary})
	if e != nil {
		return e
	}
	peers, e := w.related(ctx, j, base, model, doc)
	if e != nil {
		return e
	}
	var hints []string
	for _, peer := range peers {
		hints = append(hints, peer.label)
	}
	if len(hints) > 0 {
		hints = append(hints, subjectHint(j.path, tags))
		sort.Strings(hints)
	}
	proposal, e := w.Client.ProposeRoutes(ctx, &pb.Query{Text: string(input), Passages: hints})
	if e != nil {
		return e
	}
	kind := proposal.DocumentType
	record := false
	switch kind {
	case "resume", "invoice", "receipt", "certificate", "bank statement":
		record = true
	}
	existing := map[string]bool{}
	shared := map[string]bool{}
	paths := []string{}
	for _, p := range tree[1:] {
		existing[p] = true
		if !containerOnly(tree, p) {
			paths = append(paths, p)
		}
	}
	for _, r := range proposal.Routes {
		r.Topic = strings.Join(strings.Fields(strings.ReplaceAll(r.Topic, "_", " ")), " ")
		r.Parent = strings.Join(strings.Fields(strings.ReplaceAll(r.Parent, "_", " ")), " ")
		// Only a shared subject can justify a new topic directory.
		if !record && (!r.Shared || len(peers) == 0) {
			continue
		}
		if !valid(r.Parent) {
			r.Parent = ""
		}
		if !valid(r.Topic) {
			continue
		}
		parent := base
		if r.Parent != "" && norm(r.Parent) != norm(base) && norm(r.Parent) != norm(r.Topic) {
			parent = filepath.Join(base, r.Parent)
			for _, p := range tree[1:] {
				if filepath.Dir(p) == base && norm(filepath.Base(p)) == norm(r.Parent) {
					parent = p
					break
				}
			}
		}
		path := filepath.Join(parent, r.Topic)
		if r.Shared {
			shared[path] = true
		}
		if _, seen := existing[path]; !seen {
			paths = append(paths, path)
			existing[path] = false
		}
	}
	var pool []candidate
	for _, p := range paths {
		c, err := w.profile(ctx, p, model)
		if err != nil {
			return err
		}
		c.existing = existing[p]
		c.score, err = w.similarity(ctx, c, j.id, model, doc)
		if err != nil {
			return err
		}
		if !record && !c.existing && !supportedByPeer(c, peers, base) {
			continue
		}
		pool = append(pool, c)
	}
	// For administrative records purpose outweighs incidental subject matter.
	if record {
		purpose, err := w.Client.EmbedQuery(ctx, &pb.Query{Text: kind + " " + proposal.Purpose})
		if err != nil {
			return err
		}
		b, err := Pack(purpose)
		if err != nil {
			return err
		}
		if purpose.Model != model {
			return fmt.Errorf("incompatible purpose vector")
		}
		for i, c := range pool {
			pool[i].score = .45*c.score + .55*Cos(b, c.vector)
		}
	}
	hasTitle := false
	for _, c := range pool {
		if c.score >= reuseFloor && workTitle(name) == norm(filepath.Base(c.path)) {
			hasTitle = true
		}
	}
	for i, c := range pool {
		leaf := filepath.Base(c.path)
		pool[i].shared = shared[c.path] && !hasTitle
		switch {
		case record && norm(strings.TrimSuffix(leaf, "s")) == norm(kind):
			// An explicit record type and a matching filename corroborate each other.
			if titleMatch(name, kind) {
				pool[i].score = min(1, c.score+.12)
			}
		case workTitle(name) == norm(leaf) || titleMatch(name, leaf) && (len(peers) == 0 || c.existing || shared[c.path]):
			pool[i].score = min(1, c.score+.10)
		case pool[i].shared && c.score >= reuseFloor:
			pool[i].score = min(1, c.score+.085)
		}
	}
	if len(pool) == 0 {
		return keep("no shared topic supported by two files")
	}
	best, action := choose(pool)
	// Check the winner against an independent short query. Long documents
	// can score highly for unrelated folders with similar writing styles.
	if best.path != "" && !record {
		var labels []string
		if tags != "" {
			if err := json.Unmarshal([]byte(tags), &labels); err != nil {
				return err
			}
		}
		text := []rune(name + " " + strings.Join(labels[:min(6, len(labels))], ", "))
		q, err := w.Client.EmbedQuery(ctx, &pb.Query{Text: string(text[:min(len(text), 500)])})
		if err != nil {
			return err
		}
		b, err := Pack(q)
		if err != nil {
			return err
		}
		if q.Model != model {
			return fmt.Errorf("incompatible title vector")
		}
		support := Cos(b, best.vector)
		if support < .60 || (len(peers) == 0 && support < .68 && !titleMatch(name, filepath.Base(best.path))) {
			best = candidate{}
			action = "weak title and tag support"
		}
		action += fmt.Sprintf(" (support %.3f)", support)
	}
	scores := []string{}
	for _, c := range pool {
		origin := "new"
		if c.existing {
			origin = "existing"
		}
		scores = append(scores, fmt.Sprintf("%s %s %.3f", origin, c.path, c.score))
	}
	reason := fmt.Sprintf("semantic v1 %s (%s): %s", action, kind, strings.Join(scores, ", "))
	log.Printf("[AI SCORES] %s: %s", name, reason)
	if best.path == "" {
		return keep(action)
	}
	if w.Preview {
		log.Printf("[AI PREVIEW] %s -> %s", name, best.path)
		return nil
	}
	if e = w.Sync.Organize(j.id, j.sha, j.path, w.View, base, best.path, reason, best.score, tree); e != nil {
		return e
	}
	if !best.existing && !record {
		for _, p := range peers {
			if p.folder != base || Cos(best.vector, p.vector) < reuseFloor {
				continue
			}
			// Revisit a previously deferred file when a matching folder becomes available.
			_, e = w.DB.ExecContext(ctx, `UPDATE source_files SET route_pending=1 WHERE id=? AND source_dir=? AND ai_status='INDEXED' AND route_pending=0 AND lease=0 AND EXISTS(SELECT 1 FROM virtual_links WHERE source_file_id=source_files.id AND is_user_modified=0 AND status='ACTIVE')`, p.id, w.Source)
			if e != nil {
				return e
			}
		}
	}
	return nil
}

func containerOnly(tree []string, path string) bool {
	for _, p := range tree {
		if filepath.Dir(p) == path {
			return true
		}
	}
	return false
}
