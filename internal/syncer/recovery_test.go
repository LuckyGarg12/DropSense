package syncer

import (
	"github.com/LuckyGarg12/dropsense/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func TestRecoveryAndUserRemoval(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, view := t.TempDir(), t.TempDir()
	st, e := store.NewStore(filepath.Join(t.TempDir(), "test.db"))
	must(e)
	defer st.Close()
	r := NewReconciler(st)
	sync := func() { must(r.Sync(t.Context(), dir, view)) }
	file := filepath.Join(dir, "talk.ppt")
	must(os.WriteFile(file, []byte("talk"), 0600))
	sync()
	dest := filepath.Join("Documents", "College", "DBMS")
	folder := filepath.Join(view, dest)
	must(os.MkdirAll(folder, 0755))
	_, e = st.DB().Exec("INSERT INTO pending_moves SELECT id,?,? FROM source_files", view, dest)
	must(e)
	next := filepath.Join(folder, "talk.ppt")
	must(os.Symlink(file, next))
	sync()
	if _, e = os.Lstat(filepath.Join(view, "Documents", "talk.ppt")); !os.IsNotExist(e) {
		t.Fatal("old link remains")
	}
	var user bool
	var path string
	must(st.DB().QueryRow("SELECT link_path,is_user_modified FROM virtual_links").Scan(&path, &user))
	if path != next || user {
		t.Fatal(path, user)
	}
	must(os.Remove(next))
	sync()
	sync()
	var status string
	must(st.DB().QueryRow("SELECT status FROM virtual_links").Scan(&status))
	if status != "REMOVED_BY_USER" {
		t.Fatal(status)
	}
}
