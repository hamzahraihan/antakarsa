package runner

import (
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const contractDocPath = "../../docs/agentbox-contract.md"

// readContractDoc loads the interface document every pin test checks.
func readContractDoc(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(contractDocPath)
	if err != nil {
		t.Fatalf("read %s: %v", contractDocPath, err)
	}
	return string(data)
}

// requireAll fails once with every missing snippet, so a rewrite cannot drop
// half the contract without saying which half.
func requireAll(t *testing.T, doc string, wants []string) {
	t.Helper()
	var missing []string
	for _, want := range wants {
		if !strings.Contains(doc, want) {
			missing = append(missing, want)
		}
	}
	if len(missing) > 0 {
		t.Errorf("contract document is missing: %q", missing)
	}
}

// jsonKeys returns the JSON field names of a struct type.
func jsonKeys(v any) []string {
	typ := reflect.TypeOf(v)
	keys := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	return keys
}

// TestContractDocPinsTheArgumentLayout keeps the documented invocation equal
// to the argv the adapter builds.
func TestContractDocPinsTheArgumentLayout(t *testing.T) {
	doc := readContractDoc(t)
	requireAll(t, doc, []string{
		"agentbox run --project <worktree> --json",
		"agentbox run --help",
		"agentbox --version",
	})
	requireAll(t, doc, requiredFlags)
}

// TestContractDocPinsTheEventTranslation keeps the documented event names
// equal to the ones FilterLine handles.
func TestContractDocPinsTheEventTranslation(t *testing.T) {
	doc := readContractDoc(t)
	requireAll(t, doc, []string{
		`"version":1`,
		`"type":"started"`,
		`"type":"stdout"`,
		`"type":"stderr"`,
		`"type":"denied"`,
		`"type":"limit_hit"`,
		`"type":"exited"`,
	})
}

// TestContractDocPinsTheViolationShape keeps the documented violation fields
// equal to Antakarsa's Violation model.
func TestContractDocPinsTheViolationShape(t *testing.T) {
	doc := readContractDoc(t)
	for _, key := range jsonKeys(Violation{}) {
		if !strings.Contains(doc, `"`+key+`"`) {
			t.Errorf("contract document does not mention %q", key)
		}
	}
}

// TestContractDocPinsTheKeptEnvironment keeps the documented environment
// allowlist equal to the set the adapter accepts.
func TestContractDocPinsTheKeptEnvironment(t *testing.T) {
	doc := readContractDoc(t)
	names := make([]string, 0, len(agentboxKeptEnv))
	for name := range agentboxKeptEnv {
		names = append(names, name)
	}
	sort.Strings(names)
	requireAll(t, doc, names)
}

// TestContractDocPinsTheContractVersion keeps the document number and the
// interface constant in lockstep.
func TestContractDocPinsTheContractVersion(t *testing.T) {
	doc := readContractDoc(t)
	want := "Contract version: " + itoa(AgentboxContractVersion)
	if !strings.Contains(doc, want) {
		t.Errorf("contract document does not contain %q", want)
	}
}

// TestContractDocMarksTheInterfaceUnenforced keeps the document honest: the
// stand-in proves the seam, not confinement, and the adapter has not yet run
// against a real agentbox binary.
func TestContractDocMarksTheInterfaceUnenforced(t *testing.T) {
	doc := readContractDoc(t)
	requireAll(t, doc, []string{
		"None of that is enforcement",
		"has not been exercised",
	})
}

// itoa is a small local helper so the pin test does not import strconv just
// for one conversion.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
