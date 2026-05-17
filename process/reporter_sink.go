package process

type ProgressReporter interface {
	Progress(stage string, message string, data map[string]any)
}

type ReporterSink struct {
	Reporter ProgressReporter
}

func NewReporterSink(reporter ProgressReporter) *ReporterSink {
	return &ReporterSink{Reporter: reporter}
}

func (s *ReporterSink) Emit(ev Event) error {
	if s == nil || s.Reporter == nil || ev.Phase == "start" {
		return nil
	}
	data := map[string]any{
		"run_id":         ev.RunID,
		"span_id":        ev.SpanID,
		"parent_span_id": ev.ParentSpanID,
		"kind":           ev.Kind,
		"name":           ev.Name,
		"phase":          ev.Phase,
		"duration_ms":    ev.DurationMS,
	}
	for k, v := range ev.Attrs {
		data[k] = v
	}
	if ev.Error != "" {
		data["error"] = ev.Error
	}
	message := ev.Message
	if message == "" {
		message = ev.Name + " " + ev.Phase
	}
	s.Reporter.Progress(ev.Name, message, data)
	return nil
}
