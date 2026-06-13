package evals

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"learn_agent/dal"
	"learn_agent/process"
	"learn_agent/service"
)

const defaultCasesPath = "evals/cases.json"

type Case struct {
	ID         string     `json:"id"`
	Prompt     string     `json:"prompt"`
	Assertions Assertions `json:"assertions"`
	Rubric     string     `json:"rubric,omitempty"`
}

type Assertions struct {
	Status          string `json:"status,omitempty"`
	OutputContains  string `json:"output_contains,omitempty"`
	OutputRegex     string `json:"output_regex,omitempty"`
	ArtifactPattern string `json:"artifact_pattern,omitempty"`
	MaxTokens       int    `json:"max_tokens,omitempty"`
	MaxElapsedMS    int64  `json:"max_elapsed_ms,omitempty"`
}

type TaskResult struct {
	Output    string   `json:"output"`
	TracePath string   `json:"trace_path"`
	Artifacts []string `json:"artifact_paths"`
	Status    string   `json:"status"`
	Tokens    int      `json:"tokens"`
	ElapsedMS int64    `json:"elapsed_ms"`
	Error     string   `json:"error,omitempty"`
}

type CaseResult struct {
	EvalRunID string
	Case      Case
	Task      TaskResult
	Pass      bool
	Score     float64
	Failures  []string
	Cost      float64
}

type RunOptions struct {
	CasesPath string
	Timeout   time.Duration
}

type Diff = dal.EvalDiff

func RunCLI(ctx context.Context, args []string, svc *service.AgentService, store *dal.Store) error {
	opts := RunOptions{
		CasesPath: defaultCasesPath,
		Timeout:   5 * time.Minute,
	}
	if len(args) > 0 && args[0] != "run" {
		return fmt.Errorf("未知 eval 命令: %s", args[0])
	}
	results, diff, err := Run(ctx, svc, store, opts)
	if err != nil {
		return err
	}
	printResults(results, diff)
	if hasFailure(results) {
		return fmt.Errorf("eval failed")
	}
	return nil
}

func Run(ctx context.Context, svc *service.AgentService, store *dal.Store, opts RunOptions) ([]CaseResult, Diff, error) {
	if store == nil {
		return nil, Diff{}, fmt.Errorf("eval store is nil")
	}
	if opts.CasesPath == "" {
		opts.CasesPath = defaultCasesPath
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Minute
	}

	cases, err := LoadCases(opts.CasesPath)
	if err != nil {
		return nil, Diff{}, err
	}

	evalRunID := newEvalRunID()
	previous, err := store.LatestEvalRunID()
	if err != nil {
		return nil, Diff{}, err
	}

	runCtx, run := process.StartRun(ctx, process.RunConfig{
		Workflow:   "eval.run",
		Entrypoint: "cli",
		Attrs: map[string]any{
			"eval_run_id": evalRunID,
			"cases":       len(cases),
		},
	})
	defer run.End(nil, map[string]any{"cases": len(cases)})

	results := make([]CaseResult, 0, len(cases))
	for _, c := range cases {
		caseCtx, cancel := context.WithTimeout(runCtx, opts.Timeout)
		task := RunTask(caseCtx, svc, store, c.Prompt)
		cancel()

		result := Score(evalRunID, c, task)
		results = append(results, result)
		process.Emit(runCtx, "eval.case", caseEventAttrs(result))
		if err := store.InsertEvalResult(toDALEvalResult(result)); err != nil {
			return nil, Diff{}, err
		}
	}

	diff, err := store.DiffEvalRuns(previous, evalRunID)
	if err != nil {
		return nil, Diff{}, err
	}
	return results, diff, nil
}

func LoadCases(path string) ([]Case, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cases []Case
	if err := json.Unmarshal(data, &cases); err != nil {
		return nil, err
	}
	for _, c := range cases {
		if strings.TrimSpace(c.ID) == "" {
			return nil, fmt.Errorf("eval case id is empty")
		}
		if strings.TrimSpace(c.Prompt) == "" {
			return nil, fmt.Errorf("eval case %s prompt is empty", c.ID)
		}
	}
	return cases, nil
}

func RunTask(ctx context.Context, svc *service.AgentService, store *dal.Store, prompt string) TaskResult {
	before := dataFiles()
	start := time.Now()

	session := svc.NewSession()
	result, err := svc.RunTurn(ctx, session.SessionID, prompt)
	_, _ = svc.CloseSession(session.SessionID)

	elapsed := time.Since(start)
	task := TaskResult{
		TracePath: store.AgentSessionRef(session.SessionID),
		Artifacts: newDataFiles(before, dataFiles()),
		ElapsedMS: elapsed.Milliseconds(),
	}
	if err != nil {
		task.Status = "error"
		task.Error = err.Error()
		return task
	}
	task.Status = "ok"
	task.Output = result.Answer
	task.Tokens = estimateTokens(prompt + "\n" + result.Answer)
	return task
}

func Score(evalRunID string, c Case, task TaskResult) CaseResult {
	var failures []string
	assert := c.Assertions
	if assert.Status != "" && task.Status != assert.Status {
		failures = append(failures, fmt.Sprintf("status=%s want %s", task.Status, assert.Status))
	}
	if assert.OutputContains != "" && !strings.Contains(task.Output, assert.OutputContains) {
		failures = append(failures, fmt.Sprintf("output missing %q", assert.OutputContains))
	}
	if assert.OutputRegex != "" {
		ok, err := regexp.MatchString(assert.OutputRegex, task.Output)
		if err != nil {
			failures = append(failures, "bad output_regex: "+err.Error())
		} else if !ok {
			failures = append(failures, "output_regex not matched")
		}
	}
	if assert.ArtifactPattern != "" && !artifactMatches(task.Artifacts, assert.ArtifactPattern) {
		failures = append(failures, "artifact pattern not matched: "+assert.ArtifactPattern)
	}
	if assert.MaxTokens > 0 && task.Tokens > assert.MaxTokens {
		failures = append(failures, fmt.Sprintf("tokens=%d > %d", task.Tokens, assert.MaxTokens))
	}
	if assert.MaxElapsedMS > 0 && task.ElapsedMS > assert.MaxElapsedMS {
		failures = append(failures, fmt.Sprintf("elapsed_ms=%d > %d", task.ElapsedMS, assert.MaxElapsedMS))
	}
	if task.Error != "" && assert.Status != "error" {
		failures = append(failures, task.Error)
	}

	pass := len(failures) == 0
	score := 0.0
	if pass {
		score = 1.0
	}
	return CaseResult{
		EvalRunID: evalRunID,
		Case:      c,
		Task:      task,
		Pass:      pass,
		Score:     score,
		Failures:  failures,
	}
}

func toDALEvalResult(result CaseResult) dal.EvalResult {
	return dal.EvalResult{
		EvalRunID: result.EvalRunID,
		CaseID:    result.Case.ID,
		Pass:      result.Pass,
		Score:     result.Score,
		Tokens:    result.Task.Tokens,
		Cost:      result.Cost,
		ElapsedMS: result.Task.ElapsedMS,
		Status:    result.Task.Status,
		TraceRef:  result.Task.TracePath,
		Output:    result.Task.Output,
		Failures:  result.Failures,
	}
}

func dataFiles() map[string]struct{} {
	files := map[string]struct{}{}
	_ = filepath.WalkDir("data", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.Contains(filepath.Base(path), ".sqlite") {
			return nil
		}
		files[path] = struct{}{}
		return nil
	})
	return files
}

func newDataFiles(before, after map[string]struct{}) []string {
	var out []string
	for path := range after {
		if _, ok := before[path]; !ok {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

func artifactMatches(paths []string, pattern string) bool {
	for _, path := range paths {
		ok, _ := filepath.Match(pattern, filepath.Base(path))
		if ok {
			return true
		}
		ok, _ = filepath.Match(pattern, path)
		if ok {
			return true
		}
	}
	return false
}

func estimateTokens(text string) int {
	if text == "" {
		return 0
	}
	return (len([]rune(text)) + 3) / 4
}

func newEvalRunID() string {
	return "eval-" + time.Now().Format("20060102-150405.000000000")
}

func caseEventAttrs(result CaseResult) map[string]any {
	return map[string]any{
		"eval_run_id": result.EvalRunID,
		"case_id":     result.Case.ID,
		"pass":        result.Pass,
		"score":       result.Score,
		"status":      result.Task.Status,
		"tokens":      result.Task.Tokens,
		"elapsed_ms":  result.Task.ElapsedMS,
		"trace_path":  result.Task.TracePath,
		"failures":    result.Failures,
	}
}

func printResults(results []CaseResult, diff Diff) {
	for _, result := range results {
		status := "PASS"
		if !result.Pass {
			status = "FAIL"
		}
		fmt.Printf("%s %-24s score=%.2f tokens=%d elapsed=%dms\n",
			status, result.Case.ID, result.Score, result.Task.Tokens, result.Task.ElapsedMS)
		for _, failure := range result.Failures {
			fmt.Printf("  - %s\n", failure)
		}
	}
	if diff.PreviousRunID == "" {
		fmt.Println("diff: no previous eval run")
		return
	}
	fmt.Printf("diff: previous=%s current=%s\n", diff.PreviousRunID, diff.CurrentRunID)
	if len(diff.NewFailures) == 0 && len(diff.Fixed) == 0 && len(diff.ScoreChanges) == 0 {
		fmt.Println("diff: no changes")
		return
	}
	for _, id := range diff.NewFailures {
		fmt.Println("new failure:", id)
	}
	for _, id := range diff.Fixed {
		fmt.Println("fixed:", id)
	}
	for _, change := range diff.ScoreChanges {
		fmt.Printf("score change: %s %.2f -> %.2f\n", change.CaseID, change.Before, change.After)
	}
}

func hasFailure(results []CaseResult) bool {
	for _, result := range results {
		if !result.Pass {
			return true
		}
	}
	return false
}
