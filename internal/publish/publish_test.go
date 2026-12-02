package publish

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type memStorage struct {
	mu      sync.Mutex
	objects map[string][]byte
	putErr  error
	delErr  map[string]error
}

func (m *memStorage) Put(_ context.Context, key string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.putErr != nil {
		return m.putErr
	}
	m.objects[key] = body
	return nil
}

func (m *memStorage) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.delErr[key]; err != nil {
		return err
	}
	delete(m.objects, key)
	return nil
}

type recorder struct {
	mu     sync.Mutex
	calls  []*http.Request
	bodies []string
	status int
}

func (r *recorder) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.calls = append(r.calls, req)
		r.bodies = append(r.bodies, string(body))
		r.mu.Unlock()
		w.WriteHeader(r.status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const secret = "s3cr3t-s3cr3t-s3cr3t-s3cr3t-s3cr3t"

func TestEncode(t *testing.T) {
	at := time.Date(2026, 12, 1, 15, 4, 5, 999, time.FixedZone("IST", 19800))
	body, err := Encode(Note{Title: `A <b> & "c"`, UpdatedAt: at, Markdown: "# x\n<script>"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"title":"A <b> & \"c\"","updated_at":"2026-12-01T09:34:05Z","markdown":"# x\n<script>"}`
	if string(body) != want {
		t.Fatalf("got  %s\nwant %s", body, want)
	}
	if Key("abc") != "notes/abc.json" {
		t.Fatal(Key("abc"))
	}
}

func TestUploadRevalidates(t *testing.T) {
	rec := &recorder{status: http.StatusOK}
	srv := rec.server(t)
	store := &memStorage{objects: map[string][]byte{}}
	p := NewWithStorage(store, Config{PublicURL: "https://folio.example.com", RevalidateURL: srv.URL + "/api/revalidate", RevalidateSecret: secret})

	if err := p.Upload(context.Background(), "id-1", Note{Title: "T", UpdatedAt: time.Unix(0, 0), Markdown: "m"}); err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if string(store.objects["notes/id-1.json"]) != `{"v":1,"title":"T","updated_at":"1970-01-01T00:00:00Z","markdown":"m"}` {
		t.Fatalf("object %s", store.objects["notes/id-1.json"])
	}
	if len(rec.calls) != 1 {
		t.Fatalf("calls %d", len(rec.calls))
	}
	req := rec.calls[0]
	if req.Method != http.MethodPost || req.URL.Path != "/api/revalidate" || req.Header.Get("Authorization") != "Bearer "+secret ||
		req.Header.Get("Content-Type") != "application/json" || rec.bodies[0] != `{"id":"id-1"}` {
		t.Fatalf("request %s %s %v %s", req.Method, req.URL.Path, req.Header, rec.bodies[0])
	}
	if p.URL("id-1") != "https://folio.example.com/id-1" {
		t.Fatal(p.URL("id-1"))
	}
}

func TestRevalidateFailureIsIgnored(t *testing.T) {
	rec := &recorder{status: http.StatusUnauthorized}
	srv := rec.server(t)
	store := &memStorage{objects: map[string][]byte{}}
	p := NewWithStorage(store, Config{RevalidateURL: srv.URL, RevalidateSecret: secret})
	if err := p.Upload(context.Background(), "id", Note{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Remove(context.Background(), "id"); err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if len(rec.calls) != 2 {
		t.Fatalf("calls %d", len(rec.calls))
	}
}

func TestStorageErrors(t *testing.T) {
	rec := &recorder{status: http.StatusOK}
	srv := rec.server(t)
	boom := errors.New("boom")
	store := &memStorage{objects: map[string][]byte{"notes/b.json": {}}, putErr: boom, delErr: map[string]error{"notes/a.json": boom}}
	p := NewWithStorage(store, Config{RevalidateURL: srv.URL, RevalidateSecret: secret})

	if err := p.Upload(context.Background(), "x", Note{}); !errors.Is(err, boom) {
		t.Fatalf("upload error %v", err)
	}
	if err := p.Remove(context.Background(), "a", "b"); !errors.Is(err, boom) {
		t.Fatalf("remove error %v", err)
	}
	p.Wait()
	if _, ok := store.objects["notes/b.json"]; ok {
		t.Fatal("b not deleted")
	}
	if len(rec.calls) != 1 || rec.bodies[0] != `{"id":"b"}` {
		t.Fatalf("revalidated %v", rec.bodies)
	}
	if err := p.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNoRevalidateWithoutConfig(t *testing.T) {
	store := &memStorage{objects: map[string][]byte{}}
	p := NewWithStorage(store, Config{PublicURL: "https://folio.example.com", RevalidateURL: "http://127.0.0.1:1"})
	if err := p.Upload(context.Background(), "x", Note{}); err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if p.URL("x") != "https://folio.example.com/x" {
		t.Fatal(p.URL("x"))
	}
}

func TestConfigFromEnv(t *testing.T) {
	vars := []string{"R2_ACCOUNT_ID", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY", "R2_BUCKET", "R2_ENDPOINT", "FOLIO_PUBLIC_URL", "FOLIO_REVALIDATE_URL", "FOLIO_REVALIDATE_SECRET"}
	for _, v := range vars {
		t.Setenv(v, "")
	}
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled() || cfg.Revalidates() || cfg.PublicURL != "" || len(cfg.Missing()) != 5 {
		t.Fatalf("empty config %+v %v", cfg, cfg.Missing())
	}
	if New(cfg).Enabled() {
		t.Fatal("publisher enabled without R2")
	}

	t.Setenv("R2_ACCOUNT_ID", "acct")
	t.Setenv("R2_ACCESS_KEY_ID", "key")
	t.Setenv("R2_SECRET_ACCESS_KEY", "secret")
	cfg, _ = ConfigFromEnv()
	if cfg.Enabled() || !slices.Equal(cfg.Missing(), []string{"FOLIO_PUBLIC_URL", "R2_BUCKET"}) {
		t.Fatalf("missing %v", cfg.Missing())
	}

	t.Setenv("R2_BUCKET", "folio")
	cfg, err = ConfigFromEnv()
	if err != nil || cfg.Enabled() || !slices.Equal(cfg.Missing(), []string{"FOLIO_PUBLIC_URL"}) {
		t.Fatalf("missing public url %v %v", cfg.Missing(), err)
	}

	t.Setenv("FOLIO_PUBLIC_URL", "folio.example.com")
	cfg, err = ConfigFromEnv()
	if err != nil || cfg.Enabled() || !slices.Equal(cfg.Missing(), []string{"FOLIO_PUBLIC_URL"}) {
		t.Fatalf("invalid public url %v %v", cfg.Missing(), err)
	}

	t.Setenv("FOLIO_PUBLIC_URL", "https://folio.example.com/")
	t.Setenv("FOLIO_REVALIDATE_URL", "https://folio.example.com/api/revalidate")
	t.Setenv("FOLIO_REVALIDATE_SECRET", secret)
	cfg, err = ConfigFromEnv()
	if err != nil || !cfg.Enabled() || !cfg.Revalidates() || cfg.PublicURL != "https://folio.example.com" || cfg.endpoint() != "https://acct.r2.cloudflarestorage.com" {
		t.Fatalf("full config %+v %v", cfg, err)
	}
	if !New(cfg).Enabled() {
		t.Fatal("publisher disabled")
	}

	t.Setenv("FOLIO_REVALIDATE_SECRET", "short")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("short secret accepted")
	}
	t.Setenv("FOLIO_REVALIDATE_SECRET", secret)
	t.Setenv("FOLIO_REVALIDATE_URL", "not a url")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("bad revalidate url accepted")
	}
	t.Setenv("FOLIO_REVALIDATE_URL", "")
	t.Setenv("R2_ENDPOINT", "http://127.0.0.1:9000")
	cfg, err = ConfigFromEnv()
	if err != nil || cfg.Revalidates() || cfg.endpoint() != "http://127.0.0.1:9000" {
		t.Fatalf("endpoint override %+v %v", cfg, err)
	}
}

func TestR2Requests(t *testing.T) {
	type seen struct {
		method, path, contentType, auth, body string
	}
	var (
		mu   sync.Mutex
		reqs []seen
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, seen{r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), string(body)})
		mu.Unlock()
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := NewR2(Config{AccountID: "acct", AccessKeyID: "AKID", SecretAccessKey: "SECRET", Bucket: "folio-notes", Endpoint: srv.URL})
	ctx := context.Background()
	if err := store.Put(ctx, "notes/abc.json", []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "notes/abc.json"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("requests %+v", reqs)
	}
	put, del := reqs[0], reqs[1]
	if put.method != http.MethodPut || put.path != "/folio-notes/notes/abc.json" || put.contentType != ContentType || put.body != `{"v":1}` {
		t.Fatalf("put %+v", put)
	}
	if !strings.HasPrefix(put.auth, "AWS4-HMAC-SHA256 Credential=AKID/") || !strings.Contains(put.auth, "/auto/s3/aws4_request") {
		t.Fatalf("put auth %q", put.auth)
	}
	if del.method != http.MethodDelete || del.path != "/folio-notes/notes/abc.json" {
		t.Fatalf("delete %+v", del)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer failing.Close()
	bad := NewR2(Config{AccessKeyID: "AKID", SecretAccessKey: "SECRET", Bucket: "b", Endpoint: failing.URL})
	if err := bad.Put(ctx, "notes/x.json", []byte("{}")); err == nil {
		t.Fatal("403 accepted")
	}
}
