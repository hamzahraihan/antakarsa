package contract

import "testing"

// createTaskPayload is a representative create_task request: every required
// field plus the optional ones a host commonly sends.
const createTaskPayload = `{
	"name": "issue-42",
	"prompt": "use antakarsa, ulw add auth\n  preserve indentation and 'quotes' exactly\n",
	"mode": "launch",
	"timeout": 600,
	"agent_plugins": "inherit"
}`

// BenchmarkValidateArgsCreateTask measures schema validation of one
// create_task payload. The schema cache is warmed first, so this is the
// steady-state cost a tool call pays, not the first-load cost.
func BenchmarkValidateArgsCreateTask(b *testing.B) {
	raw := []byte(createTaskPayload)
	if err := ValidateArgs("create_task", raw); err != nil {
		b.Fatalf("warm-up ValidateArgs: %v", err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ValidateArgs("create_task", raw); err != nil {
			b.Fatalf("ValidateArgs: %v", err)
		}
	}
}
