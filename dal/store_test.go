package dal

import (
	"path/filepath"
	"testing"
)

func TestEvalDiff(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "eval.sqlite"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer store.Close()

	oldRun := "eval-old"
	newRun := "eval-new"
	for _, result := range []EvalResult{
		{EvalRunID: oldRun, CaseID: "a", Pass: true, Score: 1},
		{EvalRunID: oldRun, CaseID: "b", Pass: false, Score: 0},
		{EvalRunID: newRun, CaseID: "a", Pass: false, Score: 0},
		{EvalRunID: newRun, CaseID: "b", Pass: true, Score: 1},
	} {
		if err := store.InsertEvalResult(result); err != nil {
			t.Fatalf("InsertEvalResult failed: %v", err)
		}
	}

	diff, err := store.DiffEvalRuns(oldRun, newRun)
	if err != nil {
		t.Fatalf("DiffEvalRuns failed: %v", err)
	}
	if len(diff.NewFailures) != 1 || diff.NewFailures[0] != "a" {
		t.Fatalf("NewFailures = %#v, want [a]", diff.NewFailures)
	}
	if len(diff.Fixed) != 1 || diff.Fixed[0] != "b" {
		t.Fatalf("Fixed = %#v, want [b]", diff.Fixed)
	}
	if len(diff.ScoreChanges) != 2 {
		t.Fatalf("ScoreChanges = %#v, want 2 changes", diff.ScoreChanges)
	}
}
