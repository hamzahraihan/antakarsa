package main

import (
	"strings"
	"testing"
)

func TestSandboxExtraHosts(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		want    []string
		wantErr string
	}{
		{name: "unset", value: "", want: nil},
		{name: "blank", value: "  ", want: nil},
		{
			name:  "two hosts with spaces",
			value: " api.sandbase.ai, 100milionseek.top ",
			want:  []string{"api.sandbase.ai", "100milionseek.top"},
		},
		{name: "empty entry", value: "api.example.com,", wantErr: "empty entry"},
		{name: "scheme is not a hostname", value: "https://api.example.com", wantErr: "not a plain hostname"},
		{name: "port is not a hostname", value: "api.example.com:443", wantErr: "not a plain hostname"},
		{name: "underscore is not a hostname", value: "bad_host", wantErr: "not a plain hostname"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ANTAKARSA_AGENTBOX_EXTRA_HOSTS", tc.value)
			got, err := sandboxExtraHosts()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("sandboxExtraHosts() = %v, want an error mentioning %q", got, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %q, want it to mention %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("sandboxExtraHosts(): %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("hosts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMergeNetworkHosts(t *testing.T) {
	got := mergeNetworkHosts(
		[]string{"opencode.ai"},
		[]string{"opencode.ai", "api.sandbase.ai", "API.SANDBASE.AI", "api.anthropic.com"},
	)
	want := "opencode.ai,api.sandbase.ai,api.anthropic.com"
	if strings.Join(got, ",") != want {
		t.Errorf("merged hosts = %v, want %s", got, want)
	}
	if got := mergeNetworkHosts(nil, nil); len(got) != 0 {
		t.Errorf("mergeNetworkHosts(nil, nil) = %v, want empty", got)
	}
}
