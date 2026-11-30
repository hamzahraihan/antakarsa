package contract

import "testing"

// FuzzValidateArgs exercises the real schema validator with arbitrary tool
// names and byte payloads. It asserts that validation never panics and that
// the same input always produces the same verdict and error message.
func FuzzValidateArgs(f *testing.F) {
	seeds := []struct {
		tool string
		args string
	}{
		{"create_task", `{"name":"issue-42","prompt":"ulw add auth","mode":"launch"}`},
		{"create_task", `{"name":"","prompt":"","mode":"launch","timeout":-1}`},
		{"create_task", `{"name":"x","prompt":"x","mode":"launch","bogus":1}`},
		{"create_task", `{"name":"x","prompt":"x","mode":"launch"} {"name":"y"}`},
		{"wait", `{"task_ids":["t_1"],"timeout":30}`},
		{"wait", `{"task_ids":[],"timeout":0}`},
		{"merge_task", `{"task_id":"t_1","confirm":false}`},
		{"kill_task", `{"task_id":"t_1","confirm":true,"force":true}`},
		{"get_status", `{"task_id":"t_1"}`},
		{"list_tasks", `{"status":"bogus"}`},
		{"version", `{}`},
		{"no_such_tool", `{}`},
		{"create_task", `null`},
		{"create_task", `[]`},
		{"create_task", ``},
		{"create_task", `{"timeout":1e309}`},
		{"create_task", `{"name":"\u0000","prompt":"\ud800","mode":"launch"}`},
	}
	for _, seed := range seeds {
		f.Add(seed.tool, []byte(seed.args))
	}
	f.Fuzz(func(t *testing.T, tool string, payload []byte) {
		first := ValidateArgs(tool, payload)
		second := ValidateArgs(tool, payload)
		if (first == nil) != (second == nil) {
			t.Fatalf("nondeterministic verdict for tool %q payload %q: %v then %v", tool, payload, first, second)
		}
		if first != nil && second != nil && first.Error() != second.Error() {
			t.Fatalf("nondeterministic error for tool %q payload %q: %q then %q", tool, payload, first, second)
		}
	})
}
