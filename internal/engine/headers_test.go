package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rajkumaar23/offerhound/internal/config"
)

func TestResolveHeaders(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("JWT tok-from-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OH_TEST_HEADER_ENV", "tok-from-env")
	fileRef := "file" + string(':') + "//" + secretFile

	cases := []struct {
		name    string
		in      map[string]string
		want    map[string]string
		wantErr bool
	}{
		{
			name: "file ref resolved",
			in:   map[string]string{"authorization": fileRef},
			want: map[string]string{"authorization": "JWT tok-from-file"},
		},
		{
			name: "env ref resolved",
			in:   map[string]string{"x-token": "env://OH_TEST_HEADER_ENV"},
			want: map[string]string{"x-token": "tok-from-env"},
		},
		{
			name: "literal passes through",
			in:   map[string]string{"accept": "application/json"},
			want: map[string]string{"accept": "application/json"},
		},
		{
			name: "mixed refs and literals",
			in: map[string]string{
				"accept":        "application/json",
				"authorization": fileRef,
			},
			want: map[string]string{
				"accept":        "application/json",
				"authorization": "JWT tok-from-file",
			},
		},
		{
			name:    "missing env fails loudly",
			in:      map[string]string{"x": "env://OH_DEFINITELY_MISSING_HEADER_VAR"},
			wantErr: true,
		},
		{
			name:    "missing file fails loudly",
			in:      map[string]string{"x": "file" + string(':') + "//" + filepath.Join(dir, "nope.txt")},
			wantErr: true,
		},
		{
			name: "empty map unchanged",
			in:   map[string]string{},
			want: map[string]string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveHeaders(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("key %q: got %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

// The resolved value must reach the evaluated fetch expression — and the
// raw reference string must NOT (it would ship as a broken auth header).
func TestFetchExtractResolvesHeaderRefs(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "hdr.txt")
	if err := os.WriteFile(secretFile, []byte("JWT secret-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	fb := &fakeBrowser{body: `{"items":[]}`, status: 200}
	r := &Runner{
		Source:  &config.Source{ID: "t", BaseURL: "https://example.test"},
		Browser: fb,
		Log:     io.Discard,
	}
	f := &config.FetchAPISpec{
		Name:    "t",
		URL:     "https://example.test/api",
		Headers: map[string]string{"authorization": "file" + string(':') + "//" + secretFile},
	}
	res := &Result{Complete: true}
	if err := r.fetchExtract(context.Background(), f, map[string]any{}, newLimiter(config.RateLimit{}), res, map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fb.lastExpr, "JWT secret-value") {
		t.Errorf("resolved header value missing from fetch expression: %s", fb.lastExpr)
	}
	if strings.Contains(fb.lastExpr, "file") {
		t.Errorf("raw credential reference leaked into fetch expression: %s", fb.lastExpr)
	}
}
