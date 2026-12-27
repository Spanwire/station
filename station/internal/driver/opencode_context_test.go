package driver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The model server says how much context the model has, and OpenCode gets it as the model's limit; a server that
// doesn't say, isn't there or sends the request elsewhere leaves OpenCode without one (#139).
func TestOpenCodeContext(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   int
	}{
		"llama.cpp": {200, `{"data":[{"id":"other","meta":{"n_ctx":8}},{"id":"m","meta":{"n_ctx":262144}}]}`, 87381},
		"vLLM":      {200, `{"data":[{"id":"m","max_model_len":65536}]}`, 65536},
		"too long":  {200, `{"data":[{"id":"m","max_model_len":262144}]}`, 131072},
		"says none": {200, `{"data":[{"id":"m"}]}`, 0},
		"no list":   {200, `[]`, 0},
		"refused":   {401, `{"data":[{"id":"m","max_model_len":65536}]}`, 0},
		"redirect":  {302, ``, 0},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-secret" {
					t.Errorf("asked %s", r.URL.Path)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			o := OpenCode{BaseURL: srv.URL + "/v1/", Model: "m", APIKey: "sk-secret"}.withContext(t.Context())
			if o.Context != c.want {
				t.Fatalf("context %d, want %d", o.Context, c.want)
			}
			cfg, _ := json.Marshal(openCodeConfig(o))
			if got := strings.Contains(string(cfg), `"limit"`); got != (c.want > 0) {
				t.Errorf("limit in the configuration: %v\n%s", got, cfg)
			}
		})
	}
	if o := (OpenCode{BaseURL: "http://127.0.0.1:1/v1", Model: "m"}).withContext(t.Context()); o.Context != 0 {
		t.Errorf("no server: %d", o.Context)
	}
}

// The limit leaves room for the answer also where the context is small.
func TestOpenCodeLimit(t *testing.T) {
	for context, output := range map[int]int{131072: 32000, 16384: 4096} {
		cfg, _ := json.Marshal(openCodeConfig(OpenCode{Model: "m", Context: context}))
		want, _ := json.Marshal(map[string]int{"context": context, "output": output})
		if !strings.Contains(string(cfg), `"limit":`+string(want)) {
			t.Errorf("want %s in %s", want, cfg)
		}
	}
}
