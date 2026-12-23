package ai

import (
	"encoding/binary"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

const (
	reuseFloor          = .65
	createFloor         = .76
	createAdvantage     = .05
	ambiguityGap        = .04
	duplicateSimilarity = .90
)

type candidate struct {
	shared   bool
	path     string
	aliases  []string
	vector   []byte
	score    float64
	existing bool
}

func norm(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}
func valid(s string) bool {
	return norm(s) != "" && len(s) <= 70 && filepath.IsLocal(s) && strings.Trim(s, " .") == s && strings.IndexFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -_&()", r)
	}) < 0
}

// Normalize each input before pooling so chunk length and vector magnitude
// cannot give an individual passage disproportionate influence.
type accumulator [768]float64

func (a *accumulator) add(b []byte, weight float64) error {
	if len(b) != 3072 {
		return fmt.Errorf("invalid vector size %d", len(b))
	}
	var v accumulator
	var sum float64
	for i := range v {
		v[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])))
		sum += v[i] * v[i]
	}
	if !(sum > 0) || math.IsInf(sum, 0) {
		return fmt.Errorf("invalid vector norm")
	}
	k := weight / math.Sqrt(sum)
	for i := range a {
		a[i] += v[i] * k
	}
	return nil
}
func (a *accumulator) unit() ([]byte, error) {
	var sum float64
	for _, x := range a {
		sum += x * x
	}
	if !(sum > 0) {
		return nil, fmt.Errorf("empty centroid")
	}
	b := make([]byte, 3072)
	for i, x := range a {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(float32(x/math.Sqrt(sum))))
	}
	return b, nil
}

func (c candidate) matches(name string) bool {
	key := norm(name)
	if key == norm(filepath.Base(c.path)) {
		return true
	}
	for _, alias := range c.aliases {
		if norm(alias) == key {
			return true
		}
	}
	return false
}
func equivalent(a, b candidate) bool {
	return a.matches(filepath.Base(b.path)) || b.matches(filepath.Base(a.path)) || Cos(a.vector, b.vector) >= duplicateSimilarity
}

// A title is a useful tie breaker for long works dominated by a single chapter.
// Missing words never disqualify a semantic match.
func titleMatch(name, topic string) bool {
	words := func(s string) string {
		return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
	}
	key := words(topic)
	return len(key) >= 3 && strings.Contains(" "+words(strings.TrimSuffix(name, filepath.Ext(name)))+" ", " "+key+" ")
}

// A phrase taken from a long filename is weak evidence for creating a new
// hierarchy. Only reward a proposed topic that names the whole work.
func workTitle(name string) string {
	title := strings.TrimSuffix(name, filepath.Ext(name))
	if _, after, ok := strings.Cut(title, " - "); ok {
		title = after
	}
	title, _, _ = strings.Cut(title, " (")
	return norm(title)
}

func choose(pool []candidate) (candidate, string) {
	sort.SliceStable(pool, func(i, j int) bool { return pool[i].score > pool[j].score })
	var old, newRoutes []candidate
	for _, c := range pool {
		if c.existing {
			old = append(old, c)
		}
	}
	for _, c := range pool {
		if c.existing {
			continue
		}
		duplicate := false
		for _, group := range [][]candidate{old, newRoutes} {
			for _, other := range group {
				if equivalent(c, other) {
					duplicate = true
					break
				}
			}
		}
		if !duplicate {
			newRoutes = append(newRoutes, c)
		}
	}
	eligible := len(old) > 0 && old[0].score >= reuseFloor
	if len(newRoutes) > 0 && newRoutes[0].score >= createFloor && (!eligible || newRoutes[0].score-old[0].score >= createAdvantage) {
		if len(newRoutes) > 1 && newRoutes[0].score-newRoutes[1].score < ambiguityGap && !newRoutes[0].shared {
			// Prefer a reusable group label in a close contest between new
			// topics, provided it clears the usual creation thresholds too.
			if next := newRoutes[1]; next.shared && next.score >= createFloor && (!eligible || next.score-old[0].score >= createAdvantage) {
				return next, "create shared"
			}
			return candidate{}, "ambiguous new topics"
		}
		return newRoutes[0], "create"
	}
	if eligible {
		// A near tie with a semantically unrelated proposed route is not
		// sufficient evidence for the existing folder.
		if len(newRoutes) > 0 && newRoutes[0].score >= old[0].score-ambiguityGap && Cos(newRoutes[0].vector, old[0].vector) < .60 {
			return candidate{}, "conflicting topics"
		}
		if len(old) > 1 && old[0].score-old[1].score < ambiguityGap {
			return candidate{}, "ambiguous existing topics"
		}
		return old[0], "reuse"
	}
	return candidate{}, "insufficient similarity"
}
