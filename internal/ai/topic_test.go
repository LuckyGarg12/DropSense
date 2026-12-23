package ai

import (
	"github.com/LuckyGarg12/dropsense/internal/pb"
	"math"
	"testing"
)

func TestRanking(t *testing.T) {
	v := &pb.Vector{Model: "test", Values: make([]float32, 768)}
	v.Values[0] = 1
	x, _ := Pack(v)
	v.Values[0], v.Values[1] = .8, .6
	y, _ := Pack(v)
	for _, tc := range []struct {
		old, next float64
		want      string
	}{
		{.81, .83, "reuse"}, {.759, .833, "create"}, {.769, .796, "reuse"},
		{.54, .62, "insufficient similarity"}, {.65, .1, "reuse"}, {.2, .76, "create"},
	} {
		_, got := choose([]candidate{{path: "Old", vector: x, existing: true, score: tc.old}, {path: "New", vector: y, score: tc.next}})
		if got != tc.want {
			t.Errorf("%+v got %s", tc, got)
		}
	}
	old := candidate{path: "Computer Networks", existing: true, score: .74, aliases: []string{"Networking"}}
	if _, act := choose([]candidate{old, {path: "Networking", score: .91}}); act != "reuse" {
		t.Fatal(act)
	}
	if _, act := choose([]candidate{old, {path: "Other", existing: true, score: .75}}); act != "ambiguous existing topics" {
		t.Fatal(act)
	}
	if _, act := choose([]candidate{{path: "One", score: .82}, {path: "Two", score: .83}}); act != "ambiguous new topics" {
		t.Fatal(act)
	}
}

func TestNormalizedCentroid(t *testing.T) {
	var a accumulator
	v := &pb.Vector{Model: "test", Values: make([]float32, 768)}
	v.Values[0] = 100
	x, _ := Pack(v)
	v.Values[0], v.Values[1] = 0, 1
	y, _ := Pack(v)
	for _, b := range [][]byte{x, y} {
		if err := a.add(b, 1); err != nil {
			t.Fatal(err)
		}
	}
	mean, e := a.unit()
	if e != nil || math.Abs(Cos(mean, x)-math.Sqrt(.5)) > 1e-6 {
		t.Fatal(e)
	}
	if _, act := choose([]candidate{{path: "Old", existing: true, vector: x, score: .72}, {path: "New", vector: y, score: .73}}); act != "conflicting topics" {
		t.Fatal(act)
	}
	if _, act := choose([]candidate{{path: "First", existing: true, vector: x, score: .72}, {path: "Different", vector: x, score: .95}}); act != "reuse" {
		t.Fatal(act)
	}
}

func TestSharedSubjectBreaksColdStartTie(t *testing.T) {
	for _, tc := range []struct {
		group float64
		want  string
	}{
		{.81, "Group"}, {.79, "Group"}, {.759, ""}, {.73, "Chapter"},
	} {
		best, _ := choose([]candidate{{path: "Group", shared: true, score: tc.group}, {path: "Chapter", score: .79}})
		if best.path != tc.want {
			t.Errorf("group %.3f: got %q want %q", tc.group, best.path, tc.want)
		}
	}
}
