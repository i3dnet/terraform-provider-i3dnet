package flexkube_api

import (
	"net/http"
	"strings"
	"testing"
)

func TestDiagnosticDetailHints(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   string
	}{
		{http.StatusUnauthorized, "", "check the provider api_key"},
		{http.StatusForbidden, "E040090", "not enabled for FlexKube"},
		{http.StatusConflict, "E040530", "has no network (VLAN)"},
	} {
		e := &APIError{StatusCode: tc.status, Problem: &Problem{Code: tc.code}}
		if got := e.DiagnosticDetail(); !strings.Contains(got, tc.want) {
			t.Errorf("%d %s: detail %q lacks %q", tc.status, tc.code, got, tc.want)
		}
	}
	other := &APIError{StatusCode: http.StatusConflict, Problem: &Problem{Code: "E040250"}}
	if strings.Contains(other.DiagnosticDetail(), "network") {
		t.Errorf("E040250 must not carry the network hint")
	}
}
