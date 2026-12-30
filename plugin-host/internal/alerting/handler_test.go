package alerting

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPolicyIfMatchWeakTagAndUnsignedVersion(t *testing.T) {
	h := NewHandler(mhEngine(t), nil)
	for _, tc := range []struct {
		tag    string
		status int
	}{{"+2", 400}, {`"+2"`, 400}, {`W/"+2"`, 400}, {`W/"2"`, 200}, {`W/"2"`, 409}} {
		req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"rules":{"account_model_degraded":{"min_requests":5}}}`))
		req.Header.Set("If-Match", tc.tag)
		w := httptest.NewRecorder()
		h.handlePutConfig(w, req)
		if w.Code != tc.status {
			t.Fatalf("%q: %d %s", tc.tag, w.Code, w.Body.String())
		}
	}
}
