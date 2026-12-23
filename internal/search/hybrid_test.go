package search

import "testing"

func TestFusion(t *testing.T) {
	h := fuse([]Hit{{ID: 2}, {ID: 3}}, []Hit{{ID: 1}, {ID: 3}})
	if len(h) != 3 || h[0].ID != 3 || h[1].ID != 1 {
		t.Fatal(h)
	}
}
