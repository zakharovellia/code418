// Package attachments stores operator-uploaded files under <DataDir>/attachments/<token> and
// materializes a task's files into a directory the worker's sandbox reads. Files are read-only
// inputs: they never enter a worktree, and resolve() keeps them outside write reach.
package attachments

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"code418/internal/config"
	"code418/internal/db"
)

func dir() string { return filepath.Join(config.DataDir(), "attachments") }

// Path is where the stored copy of the attachment lives.
func Path(a *db.Attachment) string { return filepath.Join(dir(), a.Token) }

// Save writes the bytes under a fresh token and inserts the row. On insert failure the file is removed.
func Save(d *db.DB, name, mime string, data []byte) (*db.Attachment, error) {
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	a := &db.Attachment{Token: hex.EncodeToString(token), Name: name, Mime: mime, Size: int64(len(data)), CreatedAt: db.Now()}
	if err := os.MkdirAll(dir(), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(Path(a), data, 0o644); err != nil {
		return nil, err
	}
	r, err := d.Exec(`insert into attachments (token, name, size, mime, created_at) values (?, ?, ?, ?, ?)`,
		a.Token, a.Name, a.Size, a.Mime, a.CreatedAt)
	if err != nil {
		_ = os.Remove(Path(a))
		return nil, err
	}
	a.ID, _ = r.LastInsertId()
	return a, nil
}

// File is one materialized attachment: the path the sandbox may read and the size in bytes.
type File struct {
	Path string
	Size int64
}

// Materialize copies every attachment of the task into <DataDir>/attachments/task-<key>/ and returns
// the resulting files in task order; nil when the task has none. The returned paths are the single
// source for the brief, so they stay correct when duplicates are renamed. Idempotent: the directory is
// removed and recreated, so a retried spawn converges on the same set. Duplicate stored names become
// "name (2).ext", "name (3).ext"….
func Materialize(d *db.DB, taskID int64, taskKey string) ([]File, error) {
	list, err := d.TaskAttachments(taskID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	target := filepath.Join(dir(), "task-"+taskKey)
	if err := os.RemoveAll(target); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	files := make([]File, 0, len(list))
	for _, a := range list {
		p := filepath.Join(target, unique(a.Name, taken))
		if err := copyFile(Path(&a), p); err != nil {
			return nil, err
		}
		files = append(files, File{Path: p, Size: a.Size})
	}
	return files, nil
}

// unique returns name, or the first free "name (2).ext"… variant within one materialization.
func unique(name string, taken map[string]bool) string {
	if !taken[name] {
		taken[name] = true
		return name
	}
	stem, ext := strings.TrimSuffix(name, filepath.Ext(name)), filepath.Ext(name)
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if !taken[cand] {
			taken[cand] = true
			return cand
		}
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
