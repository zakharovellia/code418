package attachments

import (
	"os"
	"path/filepath"
	"testing"

	"code418/internal/db"
)

func testDB(t *testing.T) *db.DB {
	t.Helper()
	t.Setenv("CODE418_HOME", t.TempDir())
	d, err := db.Open()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSaveAndPath(t *testing.T) {
	d := testDB(t)
	a, err := Save(d, "spec.md", "text/markdown", []byte("hello attachment"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "spec.md" || a.Size != 16 || a.Token == "" || a.Mime != "text/markdown" {
		t.Fatalf("row: %+v", a)
	}
	if b, err := os.ReadFile(Path(a)); err != nil || string(b) != "hello attachment" {
		t.Fatalf("stored bytes: %q, %v", b, err)
	}
}

func TestMaterializeIdempotentWithDuplicates(t *testing.T) {
	d := testDB(t)
	a1, err := Save(d, "run.log", "", []byte("line one"))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := Save(d, "run.log", "", []byte("line two longer"))
	if err != nil {
		t.Fatal(err)
	}
	tk, created, err := d.InsertTaskWith(db.NewTask{Repo: "r", Title: "x"}, []int64{a1.ID, a2.ID})
	if err != nil || !created {
		t.Fatalf("insert: %v created=%v", err, created)
	}
	files, err := Materialize(d, tk.ID, tk.Key)
	if err != nil || len(files) != 2 {
		t.Fatalf("materialize: %+v, %v", files, err)
	}
	// The returned paths are what the brief lists, so duplicates must come back under their new names.
	if filepath.Base(files[0].Path) != "run.log" || filepath.Base(files[1].Path) != "run (2).log" || files[1].Size != 15 {
		t.Fatalf("paths: %+v", files)
	}
	if b, err := os.ReadFile(files[0].Path); err != nil || string(b) != "line one" {
		t.Fatalf("first copy: %q, %v", b, err)
	}
	if b, err := os.ReadFile(files[1].Path); err != nil || string(b) != "line two longer" {
		t.Fatalf("duplicate copy: %q, %v", b, err)
	}
	// A retried spawn materializes again: the same paths, the same bytes.
	again, err := Materialize(d, tk.ID, tk.Key)
	if err != nil || len(again) != 2 || again[1].Path != files[1].Path {
		t.Fatalf("second run: %+v, %v", again, err)
	}
	if b, err := os.ReadFile(again[1].Path); err != nil || string(b) != "line two longer" {
		t.Fatalf("second run lost a copy: %q, %v", b, err)
	}
	empty, _, err := d.InsertTask(db.NewTask{Repo: "r", Title: "y"})
	if err != nil {
		t.Fatal(err)
	}
	if files, err := Materialize(d, empty.ID, empty.Key); err != nil || files != nil {
		t.Fatalf("task without attachments: %+v, %v", files, err)
	}
}
