package evals

import "testing"

func TestScoreAppliesStructuralAssertions(t *testing.T) {
	result := Score("eval-1", Case{
		ID:     "ready",
		Prompt: "prompt",
		Assertions: Assertions{
			Status:         "ok",
			OutputContains: "READY",
			MaxTokens:      10,
			MaxElapsedMS:   100,
		},
	}, TaskResult{
		Output:    "READY",
		Status:    "ok",
		Tokens:    2,
		ElapsedMS: 10,
	})
	if !result.Pass || result.Score != 1 {
		t.Fatalf("result = %#v, want pass score 1", result)
	}
}
