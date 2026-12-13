//go:build !unix && !windows

package cli

import "testing"

func TestDetachAttrNilOnOtherPlatforms(t *testing.T) {
	if attr := detachAttr(); attr != nil {
		t.Errorf("detachAttr() = %+v, want nil", attr)
	}
}
