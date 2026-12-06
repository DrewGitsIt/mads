package contracts

import "testing"

// The numeric and URL fields' edges: the smallest valid value is accepted and
// the next one down is refused, each naming its own field.
func TestValidateConfigBoundaries(t *testing.T) {
	tests := []struct {
		name  string
		set   func(c *Config)
		field string // the field refused; empty when the value is valid
	}{
		{"concurrency 1 is valid", func(c *Config) { c.ConcurrencyLimit = 1 }, ""},
		{"concurrency 0", func(c *Config) { c.ConcurrencyLimit = 0 }, "concurrency_limit"},
		{"synthesis debounce 0 is valid", func(c *Config) { c.SynthesisDebounceMS = 0 }, ""},
		{"synthesis debounce -1", func(c *Config) { c.SynthesisDebounceMS = -1 }, "synthesis_debounce_ms"},
		{"digest debounce 0 is valid", func(c *Config) { c.DigestDebounceMS = 0 }, ""},
		{"digest debounce -1", func(c *Config) { c.DigestDebounceMS = -1 }, "digest_debounce_ms"},
		{"shadow retention 0 is valid", func(c *Config) { c.ShadowRetentionDays = 0 }, ""},
		{"shadow retention -1", func(c *Config) { c.ShadowRetentionDays = -1 }, "shadow_retention_days"},
		{"stage timeout 0 is valid", func(c *Config) { c.PipelineStageTimeoutMinutes = 0 }, ""},
		{"stage timeout -1", func(c *Config) { c.PipelineStageTimeoutMinutes = -1 }, "pipeline_stage_timeout_minutes"},
		{"log retention 1 is valid", func(c *Config) { c.LogRetentionDays = 1 }, ""},
		{"log retention 0", func(c *Config) { c.LogRetentionDays = 0 }, "log_retention_days"},
		{"fast model https is valid", func(c *Config) { c.FastModelBaseURL = "https://models.example.com/v1" }, ""},
		{"fast model http is valid", func(c *Config) { c.FastModelBaseURL = "http://localhost:11434/v1" }, ""},
		{"fast model ftp", func(c *Config) { c.FastModelBaseURL = "ftp://models.example.com/v1" }, "fast_model_base_url"},
		{"fast model relative", func(c *Config) { c.FastModelBaseURL = "models/v1" }, "fast_model_base_url"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultConfig()
			tc.set(&c)
			verr := ValidateConfig(&c)
			if tc.field == "" {
				if !verr.Empty() {
					t.Fatalf("refused a valid value: %+v", verr.Errors)
				}
				return
			}
			if len(verr.Errors) != 1 || verr.Errors[0].Field != tc.field {
				t.Fatalf("errors = %+v, want exactly one on %s", verr.Errors, tc.field)
			}
		})
	}
}
