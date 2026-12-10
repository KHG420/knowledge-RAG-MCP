package knowledge

import "testing"

func TestGPUSchedulerAllowsOnlyConfiguredAddresses(t *testing.T) {
	t.Setenv("GPU_SCHEDULER_ALLOWED_ADDRESSES", "ollama:11434, reranker:11435")
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"http://127.0.0.1:11434/api/generate", true},
		{"http://ollama:11434/api/generate", true},
		{"http://reranker:11435/sleep", true},
		{"http://ollama:8000/sleep", false},
		{"http://docparser:8000/sleep", false},
	} {
		scheduler := NewGPUScheduler(WithSchedulerEnabled(true), WithSchedulerEmbeddingSleepURL(tc.url))
		if scheduler.Enabled() != tc.want {
			t.Errorf("scheduler for %s enabled = %t, want %t", tc.url, scheduler.Enabled(), tc.want)
		}
	}
	t.Setenv("GPU_SCHEDULER_ALLOWED_ADDRESSES", "")
	scheduler := NewGPUScheduler(
		WithSchedulerEnabled(true),
		WithSchedulerEmbeddingSleepURL("http://ollama:11434/api/generate"),
	)
	if scheduler.Enabled() {
		t.Fatal("a service address must require operator opt-in")
	}
}
