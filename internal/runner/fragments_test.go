package runner

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConfigFragments(t *testing.T) {
	var patch, contentType string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/simple-cd/configmaps", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("labelSelector"); got != "simple-cd/config=project" {
			t.Errorf("labelSelector %q", got)
		}
		w.Write([]byte(`{"items":[{"metadata":{"name":"app","annotations":{"simple-cd/accepted":"abc","simple-cd/error":"old"}},"data":{"project.yaml":"project: org/app\n"}},{"metadata":{"name":"empty"}}]}`))
	})
	mux.HandleFunc("PATCH /api/v1/namespaces/simple-cd/configmaps/app", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		patch, contentType = string(b), r.Header.Get("Content-Type")
		w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	src := ConfigFragments{Kube: &Kube{Host: srv.URL, Namespace: "simple-cd", HTTP: srv.Client()}}

	frags, err := src.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(frags) != 2 || frags[0].Name != "app" || string(frags[0].Data) != "project: org/app\n" ||
		frags[0].Accepted != "abc" || frags[0].Error != "old" || len(frags[1].Data) != 0 {
		t.Fatalf("fragments %+v", frags)
	}

	if err := src.Receipt(ctx, "app", "def", ""); err != nil {
		t.Fatal(err)
	}
	// null removes the old error; a merge patch needs its own content type.
	want := `{"metadata":{"annotations":{"simple-cd/accepted":"def","simple-cd/error":null}}}`
	if patch != want || contentType != "application/merge-patch+json" {
		t.Fatalf("patch %s (%s)", patch, contentType)
	}
}
