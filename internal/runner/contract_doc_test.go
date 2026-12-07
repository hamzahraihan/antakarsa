package runner

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

// agentboxContractDoc is the frozen interface document. The tests below keep it
// honest: a flag, field or violation key that changes in code but not here (or
// the other way round) fails, because a half-updated contract is worse than
// none.
const agentboxContractDoc = "../../docs/agentbox-contract.md"

func readAgentboxContract(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(agentboxContractDoc)
	if err != nil {
		t.Fatalf("read %s: %v", agentboxContractDoc, err)
	}
	return string(data)
}

// jsonKeys is the wire name of every field a document struct writes.
func jsonKeys(v any) []string {
	typ := reflect.TypeOf(v)
	keys := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
	}
	return keys
}

func TestContractDocPinsTheArgumentLayout(t *testing.T) {
	doc := readAgentboxContract(t)
	for _, want := range []string{
		"agentbox run --profile <path> --violations-json -- <agent-path>",
		"agentbox run --help",
		"agentbox --version",
		".antakarsa-agentbox.json",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("contract document does not show %q", want)
		}
	}
	for _, flag := range requiredFlags {
		if !strings.Contains(doc, flag) {
			t.Errorf("contract document does not name the required flag %q", flag)
		}
	}
}

func TestContractDocPinsTheProfileDocument(t *testing.T) {
	doc := readAgentboxContract(t)
	for _, key := range append(jsonKeys(agentboxProfileDocument{}), jsonKeys(limitsDocument{})...) {
		if !strings.Contains(doc, key) {
			t.Errorf("contract document does not document the profile field %q", key)
		}
	}
	if !strings.Contains(doc, "Omitted entirely when no ceiling is set") {
		t.Error("contract document does not say that an unset limits block is omitted")
	}
}

func TestContractDocPinsTheViolationShape(t *testing.T) {
	doc := readAgentboxContract(t)
	for _, key := range jsonKeys(Violation{}) {
		if !strings.Contains(doc, `"`+key+`"`) {
			t.Errorf("contract document does not document the violation key %q", key)
		}
	}
}

func TestContractDocPinsTheContractVersion(t *testing.T) {
	doc := readAgentboxContract(t)
	want := fmt.Sprintf("Contract version: %d", AgentboxContractVersion)
	if !strings.Contains(doc, want) {
		t.Errorf("contract document does not carry %q", want)
	}
}

// TestContractDocMarksTheInterfaceUnenforced keeps the honest half of the
// document pinned: it must say the interface has not run against a real
// sandbox, so nobody reads the stand-in tests as enforcement.
func TestContractDocMarksTheInterfaceUnenforced(t *testing.T) {
	doc := readAgentboxContract(t)
	if !strings.Contains(doc, "never been\nexercised against a real `agentbox` binary") &&
		!strings.Contains(doc, "never been exercised against a real `agentbox` binary") {
		t.Error("contract document no longer says the interface is unexercised")
	}
	if !strings.Contains(doc, "None of that is enforcement") {
		t.Error("contract document no longer separates the stand-in tests from enforcement")
	}
}
