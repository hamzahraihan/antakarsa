package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hamzahraihan/antakarsa/schemas"
)

// schemaFiles is the complete set of JSON documents shipped in schemas/,
// including the definitions-only common.json. contract.json is added by the
// contract-version work and must be embedded as well.
var schemaFiles = []string{
	"check_conflicts.json",
	"common.json",
	"config.json",
	"create_task.json",
	"doctor.json",
	"event.json",
	"get_diff.json",
	"get_status.json",
	"kill_task.json",
	"list_tasks.json",
	"merge_task.json",
	"version.json",
	"wait.json",
	"contract.json",
}

func TestEmbeddedSchemasContainContractFiles(t *testing.T) {
	for _, name := range schemaFiles {
		data, err := fs.ReadFile(schemas.FS, name)
		if err != nil {
			t.Errorf("schemas.FS is missing %s: %v", name, err)
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Errorf("schemas.FS/%s is not valid JSON: %v", name, err)
		}
	}
}

func TestLoadSchemaRejectsUnsupportedKeyword(t *testing.T) {
	fsys := fstest.MapFS{
		"bogus.json": &fstest.MapFile{
			Data: []byte(`{"type":"object","oneOf":[{"type":"string"}]}`),
		},
	}
	_, err := loadSchema(fsys, "bogus")
	if err == nil {
		t.Fatal("loadSchema accepted a schema with oneOf")
	}
	for _, want := range []string{"oneOf", "bogus.json"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if !errors.Is(err, ErrInvalidInput) {
		t.Errorf("errors.Is(%v, ErrInvalidInput) = false, want true", err)
	}
}

func TestLoadSchemaRejectsUnsupportedKeywordInNestedDef(t *testing.T) {
	fsys := fstest.MapFS{
		"bogus.json": &fstest.MapFile{
			Data: []byte(`{"type":"object","$defs":{"result":{"type":"object","properties":{"x":{"pattern":"^a"}}}}}`),
		},
	}
	_, err := loadSchema(fsys, "bogus")
	if err == nil {
		t.Fatal("loadSchema accepted a nested unsupported keyword")
	}
	for _, want := range []string{"pattern", "$defs.result.properties.x"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestLoadSchemaRejectsUnsupportedForms(t *testing.T) {
	cases := []struct {
		name   string
		schema string
		want   string
	}{
		{"additionalProperties true", `{"type":"object","additionalProperties":true}`, "additionalProperties"},
		{"additionalProperties schema", `{"type":"object","additionalProperties":{"type":"string"}}`, "additionalProperties"},
		{"other format", `{"type":"string","format":"email"}`, "format"},
		{"unknown type", `{"type":"weird"}`, "weird"},
		{"unknown union type", `{"type":["string","weird"]}`, "weird"},
		{"tuple items", `{"type":"array","items":[{"type":"string"}]}`, "items"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				"bogus.json": &fstest.MapFile{Data: []byte(tc.schema)},
			}
			_, err := loadSchema(fsys, "bogus")
			if err == nil {
				t.Fatalf("loadSchema accepted %s", tc.schema)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
		})
	}
}

func TestLoadSchemaCommonDefinitions(t *testing.T) {
	schema, err := LoadSchema("common")
	if err != nil {
		t.Fatalf("LoadSchema(common): %v", err)
	}
	if _, ok := schema["$defs"]; !ok {
		t.Fatal("common schema has no $defs")
	}
	if err := ValidateResult("common", map[string]any{"ok": true}); err == nil {
		t.Fatal("ValidateResult(common) should fail: common has no $defs.result")
	}
}

func TestLoadSchemaReturnsCachedSchema(t *testing.T) {
	first, err := LoadSchema("list_tasks")
	if err != nil {
		t.Fatalf("LoadSchema(list_tasks): %v", err)
	}
	second, err := LoadSchema("list_tasks")
	if err != nil {
		t.Fatalf("second LoadSchema(list_tasks): %v", err)
	}
	// The embedded schema is immutable, so a repeat load must serve the
	// same cached map rather than re-reading and re-decoding it.
	if fmt.Sprintf("%p", first) != fmt.Sprintf("%p", second) {
		t.Error("repeated LoadSchema did not return the cached schema")
	}
	// The cached schema still validates correctly.
	if err := ValidateArgs("list_tasks", []byte(`{}`)); err != nil {
		t.Errorf("ValidateArgs with cached schema: %v", err)
	}
	if err := ValidateArgs("list_tasks", []byte(`{"status":"bogus"}`)); err == nil {
		t.Error("ValidateArgs accepted invalid args against the cached schema")
	}
}

func TestValidateArgsUnknownTool(t *testing.T) {
	if err := ValidateArgs("no_such_tool", []byte(`{}`)); err == nil {
		t.Fatal("ValidateArgs with an unknown tool succeeded")
	}
}

func decodeResult(t *testing.T, raw string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("decode result %q: %v", raw, err)
	}
	return value
}

func TestValidArgsAndResults(t *testing.T) {
	cases := []struct {
		tool   string
		args   string
		result string
	}{
		{
			tool:   "create_task",
			args:   `{"name":"issue-42","prompt":"add auth","mode":"launch","timeout":30,"agent":"testagent","on_collision":"fail"}`,
			result: `{"task_id":"t_1","worktree_path":".ak/worktree-issue-42","branch":"ak/issue-42","repo_root":"/repo","mode":"launch","status":"running","pid":4242,"timeout":30,"gitignore_warning":null}`,
		},
		{
			tool:   "list_tasks",
			args:   `{"limit":2,"cursor":"eyJ2IjoxfQ"}`,
			result: `{"tasks":[{"task_id":"t_1","name":"issue-42","mode":"launch","status":"running","branch":"ak/issue-42","worktree_path":".ak/worktree-issue-42","base_branch":"main","created_at":"2026-11-30T10:00:00Z"}],"next_cursor":"eyJ2IjoxfQ"}`,
		},
		{
			tool:   "list_tasks",
			args:   `{}`,
			result: `{"tasks":[{"task_id":"t_1","name":"issue-42","mode":"launch","status":"running","branch":"ak/issue-42","worktree_path":".ak/worktree-issue-42","base_branch":"main","created_at":"2026-11-30T10:00:00Z"}]}`,
		},
		{
			tool:   "session_status",
			args:   `{}`,
			result: `{"session":"sess-a","limit":8,"active_count":2,"remaining":6,"active_tasks":[{"task_id":"t_1","kind":"task","name":"issue-42","repo_root":"/repo","mode":"launch","status":"running","created_at":"2026-11-30T10:00:00Z"},{"task_id":"r_2","kind":"reservation","name":null,"repo_root":"/repo","mode":"attach","status":"reserved","created_at":"2026-11-30T10:00:01Z"}]}`,
		},
		{
			tool:   "session_status",
			args:   `{}`,
			result: `{"session":"(default)","limit":8,"active_count":0,"remaining":8,"active_tasks":[]}`,
		},
		{
			tool:   "get_status",
			args:   `{"task_id":"t_1"}`,
			result: `{"task_id":"t_1","name":"issue-42","mode":"launch","status":"running","outcome":"unknown","pid":4242,"session_id":"s-1","branch":"ak/issue-42","base_branch":"main","worktree_path":".ak/worktree-issue-42","repo_root":"/repo","exit_code":null,"reason":null,"violations":[],"created_at":"2026-11-30T10:00:00Z","updated_at":"2026-11-30T10:01:00.123456789Z"}`,
		},
		{
			tool:   "wait",
			args:   `{"task_ids":["t_1"],"timeout":30}`,
			result: `{"outcome":"finished","finished":["t_1"],"pending":[],"tasks":[{"task_id":"t_1","status":"completed","outcome":"clean_exit"}]}`,
		},
		{
			tool:   "get_diff",
			args:   `{"task_id":"t_1","stat":true}`,
			result: `{"task_id":"t_1","branch":"ak/issue-42","base_branch":"main","diff":"+x","stat":"1 file"}`,
		},
		{
			tool:   "check_conflicts",
			args:   `{"task_id":"t_1"}`,
			result: `{"task_id":"t_1","branch":"ak/issue-42","base_branch":"main","conflicted":false,"conflicts":[]}`,
		},
		{
			tool:   "merge_task",
			args:   `{"task_id":"t_1","confirm":true}`,
			result: `{"task_id":"t_1","branch":"ak/issue-42","base_branch":"main","status":"merged","merged":true,"commit":"abc123","reason":null}`,
		},
		{
			tool:   "merge_task",
			args:   `{"task_id":"t_1","confirm":true,"refresh_base":true}`,
			result: `{"task_id":"t_1","branch":"ak/issue-42","base_branch":"main","status":"merged","merged":true,"commit":"abc123","reason":null,"warning":"base checkout is stale"}`,
		},
		{
			tool:   "kill_task",
			args:   `{"task_id":"t_1","confirm":true,"force":true}`,
			result: `{"task_id":"t_1","status":"killed","worktree_path":".ak/worktree-issue-42","branch":"ak/issue-42","removed":true,"worktree_removed":true,"branch_deleted":true,"reason":null}`,
		},
		{
			tool:   "version",
			args:   `{}`,
			result: `{"binary_version":"0.2.0","contract_version":"1.0.0","go_version":"go1.27.1"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			if err := ValidateArgs(tc.tool, []byte(tc.args)); err != nil {
				t.Errorf("ValidateArgs(%s, %s): %v", tc.tool, tc.args, err)
			}
			if err := ValidateResult(tc.tool, decodeResult(t, tc.result)); err != nil {
				t.Errorf("ValidateResult(%s, %s): %v", tc.tool, tc.result, err)
			}
		})
	}
}

// TestGetStatusResultUsageFields pins the usage fields on get_status: the
// schema accepts a result with the fields present (reported values or
// nulls) and with them absent, and rejects a wrongly typed field.
func TestGetStatusResultUsageFields(t *testing.T) {
	base := `"task_id":"t_1","name":"issue-42","mode":"launch","status":"completed","outcome":"clean_exit","pid":null,"session_id":"s-1","branch":"ak/issue-42","base_branch":"main","worktree_path":".ak/worktree-issue-42","repo_root":"/repo","exit_code":0,"reason":null,"violations":[],"created_at":"2026-11-30T10:00:00Z","updated_at":"2026-11-30T10:01:00Z"`
	cases := []struct {
		name    string
		result  string
		wantErr bool
	}{
		{"with reported usage", `{` + base + `,"tokens_in":123,"tokens_out":45,"cost_usd":0.0123}`, false},
		{"with null usage", `{` + base + `,"tokens_in":null,"tokens_out":null,"cost_usd":null}`, false},
		{"with zero usage", `{` + base + `,"tokens_in":0,"tokens_out":0,"cost_usd":0}`, false},
		{"without usage fields", `{` + base + `}`, false},
		{"wrong tokens_in type", `{` + base + `,"tokens_in":"123"}`, true},
		{"wrong cost_usd type", `{` + base + `,"cost_usd":"0.01"}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateResult("get_status", decodeResult(t, tc.result))
			if tc.wantErr && err == nil {
				t.Fatalf("ValidateResult accepted %s, want error", tc.result)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidateResult(%s): %v", tc.result, err)
			}
			if err != nil && tc.wantErr && !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("errors.Is(%v, ErrInvalidInput) = false, want true", err)
			}
		})
	}
}

func TestValidateArgsAcceptsPositiveFractionalTimeout(t *testing.T) {
	// The schema declares timeout as a number with exclusiveMinimum 0, so a
	// positive fraction is valid; only non-positive values are rejected.
	if err := ValidateArgs("create_task", []byte(`{"name":"x","prompt":"x","mode":"launch","timeout":0.5}`)); err != nil {
		t.Fatalf("positive fractional timeout should be valid: %v", err)
	}
}

func TestValidateArgsTimeoutMaximumBoundary(t *testing.T) {
	// Timeout arguments carry maximum 9223372036: the boundary itself is
	// valid, anything above it is invalid input, for every tool whose
	// timeout arg declares the bound.
	valid := []struct{ tool, args string }{
		{"create_task", `{"name":"x","prompt":"x","mode":"launch","timeout":9223372036}`},
		{"wait", `{"task_ids":["t_1"],"timeout":9223372036}`},
		{"resume_task", `{"task_id":"t_1","prompt":"again","timeout":9223372036}`},
	}
	for _, tc := range valid {
		if err := ValidateArgs(tc.tool, []byte(tc.args)); err != nil {
			t.Errorf("ValidateArgs(%s, at-maximum) = %v, want valid", tc.tool, err)
		}
	}
	invalid := []struct{ tool, args string }{
		{"create_task", `{"name":"x","prompt":"x","mode":"launch","timeout":9223372037}`},
		{"wait", `{"task_ids":["t_1"],"timeout":9223372037}`},
		{"resume_task", `{"task_id":"t_1","prompt":"again","timeout":9223372037}`},
		{"create_task", `{"name":"x","prompt":"x","mode":"launch","timeout":9223372036.5}`},
	}
	for _, tc := range invalid {
		err := ValidateArgs(tc.tool, []byte(tc.args))
		if err == nil {
			t.Errorf("ValidateArgs(%s, above-maximum) succeeded, want error", tc.tool)
			continue
		}
		if !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ValidateArgs(%s, above-maximum) error = %v, want ErrInvalidInput", tc.tool, err)
		}
	}
}

func TestInvalidArgs(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args string
	}{
		{"wrong type for name", "create_task", `{"name":42,"prompt":"x","mode":"launch"}`},
		{"missing required", "create_task", `{"name":"x","prompt":"x"}`},
		{"extra property", "create_task", `{"name":"x","prompt":"x","mode":"launch","bogus":1}`},
		{"short name", "create_task", `{"name":"","prompt":"x","mode":"launch"}`},
		{"bad mode enum", "create_task", `{"name":"x","prompt":"x","mode":"sandbox"}`},
		{"bad on_collision enum", "create_task", `{"name":"x","prompt":"x","mode":"launch","on_collision":"bogus"}`},
		{"wrong on_collision type", "create_task", `{"name":"x","prompt":"x","mode":"launch","on_collision":1}`},
		{"negative timeout", "create_task", `{"name":"x","prompt":"x","mode":"launch","timeout":-1}`},
		{"negative fractional timeout", "create_task", `{"name":"x","prompt":"x","mode":"launch","timeout":-0.5}`},
		{"zero timeout", "create_task", `{"name":"x","prompt":"x","mode":"launch","timeout":0}`},
		{"string timeout", "create_task", `{"name":"x","prompt":"x","mode":"launch","timeout":"30"}`},
		{"empty agent", "create_task", `{"name":"x","prompt":"x","mode":"launch","agent":""}`},
		{"non-string agent", "create_task", `{"name":"x","prompt":"x","mode":"launch","agent":7}`},
		{"empty task_ids", "wait", `{"task_ids":[],"timeout":30}`},
		{"empty id in task_ids", "wait", `{"task_ids":[""],"timeout":30}`},
		{"wrong item type", "wait", `{"task_ids":[1],"timeout":30}`},
		{"extra property in wait", "wait", `{"task_ids":["t_1"],"timeout":30,"bogus":true}`},
		{"merge confirm false", "merge_task", `{"task_id":"t_1","confirm":false}`},
		{"refresh_base wrong type", "merge_task", `{"task_id":"t_1","confirm":true,"refresh_base":"yes"}`},
		{"kill confirm false", "kill_task", `{"task_id":"t_1","confirm":false}`},
		{"top-level array", "create_task", `[]`},
		{"top-level null", "create_task", `null`},
		{"trailing token", "check_conflicts", `{"task_id":"t_1"} {"task_id":"t_2"}`},
		{"malformed JSON", "create_task", `{`},
		{"empty input", "create_task", ``},
		{"bad status enum", "list_tasks", `{"status":"bogus"}`},
		{"zero limit", "list_tasks", `{"limit":0}`},
		{"negative limit", "list_tasks", `{"limit":-1}`},
		{"fractional limit", "list_tasks", `{"limit":1.5}`},
		{"string limit", "list_tasks", `{"limit":"2"}`},
		{"empty cursor", "list_tasks", `{"cursor":""}`},
		{"non-string cursor", "list_tasks", `{"cursor":7}`},
		{"stat wrong type", "get_diff", `{"task_id":"t_1","stat":"yes"}`},
		{"empty task_id", "check_conflicts", `{"task_id":""}`},
		{"session_status extra property", "session_status", `{"bogus":1}`},
		{"version extra property", "version", `{"bogus":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateArgs(tc.tool, []byte(tc.args))
			if err == nil {
				t.Fatalf("ValidateArgs(%s, %s) succeeded, want error", tc.tool, tc.args)
			}
			if !errors.Is(err, ErrInvalidInput) {
				t.Errorf("errors.Is(%v, ErrInvalidInput) = false, want true", err)
			}
		})
	}
}

func TestInvalidResults(t *testing.T) {
	cases := []struct {
		name   string
		tool   string
		result string
	}{
		{
			"fractional pid", "create_task",
			`{"task_id":"t_1","worktree_path":"w","branch":"b","repo_root":"r","mode":"launch","status":"running","pid":1.5}`,
		},
		{
			"string pid", "create_task",
			`{"task_id":"t_1","worktree_path":"w","branch":"b","repo_root":"r","mode":"launch","status":"running","pid":"42"}`,
		},
		{
			"missing required", "create_task", `{"task_id":"t_1"}`,
		},
		{
			"extra property", "create_task",
			`{"task_id":"t_1","worktree_path":"w","branch":"b","repo_root":"r","mode":"launch","status":"running","bogus":1}`,
		},
		{
			"bad status enum", "create_task",
			`{"task_id":"t_1","worktree_path":"w","branch":"b","repo_root":"r","mode":"launch","status":"bogus"}`,
		},
		{
			"bad date-time", "get_status",
			`{"task_id":"t_1","name":"n","mode":"launch","status":"running","outcome":"unknown","session_id":"s","branch":"b","base_branch":"main","worktree_path":"w","repo_root":"r","created_at":"not-a-date","updated_at":"2026-11-30T10:00:00Z"}`,
		},
		{
			"wrong outcome type", "get_status",
			`{"task_id":"t_1","name":"n","mode":"launch","status":"running","outcome":42,"session_id":"s","branch":"b","base_branch":"main","worktree_path":"w","repo_root":"r","created_at":"2026-11-30T10:00:00Z","updated_at":"2026-11-30T10:00:00Z"}`,
		},
		{
			"missing created_at in item", "list_tasks",
			`{"tasks":[{"task_id":"t_1","name":"n","mode":"launch","status":"running","branch":"b","worktree_path":"w","base_branch":"main"}]}`,
		},
		{
			"wrong next_cursor type", "list_tasks", `{"tasks":[],"next_cursor":1}`,
		},
		{
			"bad outcome enum", "wait",
			`{"outcome":"maybe","finished":[],"pending":[],"tasks":[]}`,
		},
		{
			"wrong merged type", "merge_task",
			`{"task_id":"t_1","branch":"b","base_branch":"main","status":"merged","merged":"yes","commit":"c"}`,
		},
		{
			"wrong warning type", "merge_task",
			`{"task_id":"t_1","branch":"b","base_branch":"main","status":"merged","merged":true,"commit":"c","warning":1}`,
		},
		{
			"missing contract_version", "version", `{"binary_version":"0.2.0"}`,
		},
		{
			"missing reason on kill result", "kill_task",
			`{"task_id":"t_1","status":"killed","worktree_path":"w","branch":"b","removed":false,"worktree_removed":false,"branch_deleted":false}`,
		},
		{
			"wrong conflicts type", "check_conflicts",
			`{"task_id":"t_1","branch":"b","base_branch":"main","conflicted":false,"conflicts":"x"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateResult(tc.tool, decodeResult(t, tc.result))
			if err == nil {
				t.Fatalf("ValidateResult(%s, %s) succeeded, want error", tc.tool, tc.result)
			}
			if !errors.Is(err, ErrInvalidInput) {
				t.Errorf("errors.Is(%v, ErrInvalidInput) = false, want true", err)
			}
		})
	}
}

func TestEventRecordMatchesSchema(t *testing.T) {
	record := EventRecord{
		ID:      7,
		TaskID:  "t_1",
		Seq:     3,
		At:      "2026-12-05T10:00:00.123456789Z",
		Kind:    "lifecycle",
		Message: "task created",
	}
	if err := ValidateResult("event", record); err != nil {
		t.Fatalf("ValidateResult: %v", err)
	}

	bad := record
	bad.Seq = 0
	if err := ValidateResult("event", bad); err == nil {
		t.Fatal("ValidateResult accepted seq 0")
	}
}

// TestErrorEnvelopeMatchesCommonSchema pins the envelope shape to the schema
// that documents it: codes must be in the enum, details object or null, and
// no extra field is allowed.
func TestErrorEnvelopeMatchesCommonSchema(t *testing.T) {
	schema, err := LoadSchema("common")
	if err != nil {
		t.Fatalf("LoadSchema(common): %v", err)
	}
	defs, ok := schema["$defs"].(map[string]any)
	if !ok {
		t.Fatal("common schema has no $defs")
	}
	envSchema, ok := defs["Envelope"].(map[string]any)
	if !ok {
		t.Fatal("common schema has no $defs.Envelope")
	}
	valid := []any{
		ErrorEnvelopeFor(Wrap(ErrInvalidInput, "bad args")),
		ErrorEnvelopeFor(WithDetails(Wrap(ErrNotFound, "task t-1 not found"), map[string]any{"task_id": "t-1"})),
		ErrorEnvelopeFor(errors.New("boom")),
	}
	for _, env := range valid {
		normalised, err := normalise(env)
		if err != nil {
			t.Fatalf("normalise: %v", err)
		}
		if err := validateValue(envSchema, normalised, "$.Envelope"); err != nil {
			t.Errorf("envelope %+v does not match common schema: %v", env, err)
		}
	}
	for _, code := range []string{
		CodeInvalidInput, CodeNotFound, CodeConflict, CodeChecksFailed,
		CodeNeedsConfirmation, CodeHasChanges, CodeSessionTaskLimit,
		CodeAgentFailure, CodeTimeout, CodeUnsupported, CodeRecursion,
		CodeDirtyWorktree, CodeCrossBoundary, CodeInternal,
	} {
		normalised, err := normalise(Envelope{OK: false, Error: "x", Code: code})
		if err != nil {
			t.Fatalf("normalise: %v", err)
		}
		if err := validateValue(envSchema, normalised, "$.Envelope"); err != nil {
			t.Errorf("code %q is not accepted by the common schema: %v", code, err)
		}
	}
	bad := map[string]any{"ok": false, "error": "x", "code": "not_a_code", "details": nil}
	if err := validateValue(envSchema, bad, "$.Envelope"); err == nil {
		t.Fatal("schema accepted an undocumented error code")
	}
	extra := map[string]any{"ok": false, "error": "x", "code": CodeInternal, "details": nil, "extra": 1}
	if err := validateValue(envSchema, extra, "$.Envelope"); err == nil {
		t.Fatal("schema accepted an extra envelope field")
	}
}

func TestValidateResultAcceptsGoValues(t *testing.T) {
	result := map[string]any{
		"task_id":       "t_1",
		"worktree_path": "w",
		"branch":        "b",
		"repo_root":     "r",
		"mode":          "launch",
		"status":        "running",
		"pid":           float64(4242),
		"timeout":       float64(30),
	}
	if err := ValidateResult("create_task", result); err != nil {
		t.Fatalf("ValidateResult with float64 numbers: %v", err)
	}
	if err := ValidateResult("version", VersionResult{
		BinaryVersion:   BinaryVersion,
		ContractVersion: ContractVersion,
	}); err != nil {
		t.Fatalf("ValidateResult with a struct: %v", err)
	}
}
