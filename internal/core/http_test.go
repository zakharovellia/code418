package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/secrets"
)

// httpTestCore returns a core with one repo and two tokens: the admin ("admin-tok") and an external one ("user-tok").
func httpTestCore(t *testing.T) (*Core, string, string) {
	t.Helper()
	d := testDB(t)
	cfg := config.Default()
	cfg.Repos["demo"] = config.Repo{Path: t.TempDir()}
	c := New(cfg, d)
	_, err := d.Exec(`insert into tokens (name, hash, admin, created_at) values ('admin', ?, 1, ?)`, secrets.HashToken("admin-tok"), db.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Exec(`insert into tokens (name, hash, admin, created_at) values ('ext', ?, 0, ?)`, secrets.HashToken("user-tok"), db.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c, "admin-tok", "user-tok"
}

func callAPI(t *testing.T, c *Core, token, method, path, ctype string, body []byte) (*http.Response, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	w := httptest.NewRecorder()
	c.Handler("").ServeHTTP(w, req)
	res := w.Result()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return res, out
}

func multipartBody(t *testing.T, field, filename string, content []byte) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile(field, filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), buf.Bytes()
}

func upload(t *testing.T, c *Core, token, name string, content []byte) (*http.Response, map[string]any) {
	t.Helper()
	ct, body := multipartBody(t, "file", name, content)
	return callAPI(t, c, token, "POST", "/api/attachments", ct, body)
}

func TestAttachmentUploadOK(t *testing.T) {
	c, admin, _ := httpTestCore(t)
	res, out := upload(t, c, admin, "spec.md", []byte("hello attachment"))
	if res.StatusCode != 201 {
		t.Fatalf("status %d: %v", res.StatusCode, out)
	}
	// CreateFormFile stamps "application/octet-stream", so the part header supplies the mime...
	if out["name"] != "spec.md" || out["size"] != float64(16) || out["mime"] != "application/octet-stream" {
		t.Fatalf("attachment json: %v", out)
	}
	// ...and a part without a Content-Type header falls back to the same default.
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="bare.bin"`}})
	part.Write([]byte("raw"))
	w.Close()
	res, out = callAPI(t, c, admin, "POST", "/api/attachments", w.FormDataContentType(), buf.Bytes())
	if res.StatusCode != 201 || out["name"] != "bare.bin" || out["mime"] != "application/octet-stream" {
		t.Fatalf("part without mime: %d %v", res.StatusCode, out)
	}
	var tok string
	if err := c.DB.QueryRow(`select token from attachments where name = 'spec.md'`).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(config.DataDir(), "attachments", tok))
	if err != nil || string(b) != "hello attachment" {
		t.Fatalf("stored bytes: %q, %v", b, err)
	}
}

func TestAttachmentUploadRejected(t *testing.T) {
	c, admin, _ := httpTestCore(t)
	// oversize: one byte over the 20 MiB cap
	res, out := upload(t, c, admin, "big.bin", bytes.Repeat([]byte("x"), 20<<20+1))
	if res.StatusCode != 400 || !strings.Contains(fmt.Sprint(out["error"]), "20 MiB") {
		t.Fatalf("oversize: %d %v", res.StatusCode, out)
	}
	// empty file
	if res, out = upload(t, c, admin, "empty.txt", nil); res.StatusCode != 400 {
		t.Fatalf("empty file: %d %v", res.StatusCode, out)
	}
	// unsafe names
	for _, name := range []string{"", ".", ".."} {
		if res, out = upload(t, c, admin, name, []byte("x")); res.StatusCode != 400 {
			t.Fatalf("name %q: %d %v", name, res.StatusCode, out)
		}
	}
	// two files instead of exactly one
	var buf bytes.Buffer
	w2 := multipart.NewWriter(&buf)
	fw, _ := w2.CreateFormFile("file", "a.txt")
	fw.Write([]byte("a"))
	fw2, _ := w2.CreateFormFile("file", "b.txt")
	fw2.Write([]byte("b"))
	w2.Close()
	if res, out = callAPI(t, c, admin, "POST", "/api/attachments", w2.FormDataContentType(), buf.Bytes()); res.StatusCode != 400 {
		t.Fatalf("two files: %d %v", res.StatusCode, out)
	}
	// not admin
	if res, _ = upload(t, c, "", "x.txt", []byte("x")); res.StatusCode != 401 {
		t.Fatalf("no token: %d", res.StatusCode)
	}
	if res, _ = upload(t, c, "user-tok", "x.txt", []byte("x")); res.StatusCode != 403 {
		t.Fatalf("external token: %d", res.StatusCode)
	}
}

func TestTaskWithAttachments(t *testing.T) {
	c, admin, _ := httpTestCore(t)
	_, a1 := upload(t, c, admin, "one.txt", []byte("first"))
	_, a2 := upload(t, c, admin, "two.csv", []byte("second"))
	create := func(ids string) (*http.Response, map[string]any) {
		body := fmt.Sprintf(`{"repo":"demo","title":"with files","attachment_ids":[%s]}`, ids)
		return callAPI(t, c, admin, "POST", "/api/tasks", "application/json", []byte(body))
	}
	res, out := create(fmt.Sprintf("%v, %v", int64(a1["id"].(float64)), int64(a2["id"].(float64))))
	if res.StatusCode != 201 {
		t.Fatalf("create: %d %v", res.StatusCode, out)
	}
	atts, ok := out["attachments"].([]any)
	if !ok || len(atts) != 2 || out["attachments_count"] != float64(2) {
		t.Fatalf("created task: %v", out)
	}
	key := out["key"].(string)
	res, out = callAPI(t, c, admin, "GET", "/api/tasks/"+key, "", nil)
	if res.StatusCode != 200 || out["attachments_count"] != float64(2) {
		t.Fatalf("GET: %d %v", res.StatusCode, out)
	}
	// unknown id
	if res, out = create("999"); res.StatusCode != 400 || !strings.Contains(fmt.Sprint(out["error"]), "999") {
		t.Fatalf("unknown id: %d %v", res.StatusCode, out)
	}
	// an id already bound to the task above must not rebind
	id1 := int64(a1["id"].(float64))
	if res, out = create(fmt.Sprint(id1)); res.StatusCode != 400 || !strings.Contains(fmt.Sprint(out["error"]), "already bound") {
		t.Fatalf("rebound id: %d %v", res.StatusCode, out)
	}
}

func TestAttachmentIDsAdminOnly(t *testing.T) {
	c, admin, user := httpTestCore(t)
	_, a := upload(t, c, admin, "notes.txt", []byte("secret-ish"))
	body := fmt.Sprintf(`{"repo":"demo","title":"x","attachment_ids":[%v]}`, int64(a["id"].(float64)))
	res, out := callAPI(t, c, user, "POST", "/api/tasks", "application/json", []byte(body))
	if res.StatusCode != 400 || out["error"] != "attachment_ids are available only to the admin token" {
		t.Fatalf("external token with ids: %d %v", res.StatusCode, out)
	}
	// the same token without attachment_ids still creates tasks
	res, out = callAPI(t, c, user, "POST", "/api/tasks", "application/json", []byte(`{"repo":"demo","title":"plain"}`))
	if res.StatusCode != 201 || out["attachments_count"] != nil {
		t.Fatalf("plain create: %d %v", res.StatusCode, out)
	}
}
