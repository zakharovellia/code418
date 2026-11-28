// Package secrets stores values encrypted with AES-256-GCM. The master key never enters the DB.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"code418/internal/config"
	"code418/internal/db"
)

// MasterKey: CODE418_MASTER_KEY (64 hex chars) or a 0600 file next to the config, created on first use.
func MasterKey() ([]byte, error) {
	if v := os.Getenv("CODE418_MASTER_KEY"); v != "" {
		return hex.DecodeString(v)
	}
	p := filepath.Join(config.ConfigDir(), "master.key")
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return nil, err
		}
		if err := config.EnsureDirs(); err != nil {
			return nil, err
		}
		return k, os.WriteFile(p, []byte(hex.EncodeToString(k)), 0o600)
	}
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimSpace(string(b)))
}

func aead() (cipher.AEAD, error) {
	k, err := MasterKey()
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// Scopes: "global", "task:<id>", "provider:<name>", "plugin:<name>", "repo:<name>".
func TaskScope(id int64) string { return fmt.Sprintf("task:%d", id) }

// RepoScope holds the PAT used to clone and push one repository.
func RepoScope(name string) string { return "repo:" + name }

func Put(d *db.DB, name, scope, value string, ttlSec int64) error {
	g, err := aead()
	if err != nil {
		return err
	}
	iv := make([]byte, g.NonceSize())
	if _, err := rand.Read(iv); err != nil {
		return err
	}
	ct := g.Seal(nil, iv, []byte(value), []byte(scope+"|"+name))
	var exp any
	if ttlSec > 0 {
		exp = db.Now() + ttlSec*1000
	}
	_, err = d.Exec(`insert into secrets (name, scope, iv, ct, expires_at, created_at) values (?, ?, ?, ?, ?, ?)
		on conflict(name, scope) do update set iv = excluded.iv, ct = excluded.ct, expires_at = excluded.expires_at`,
		name, scope, iv, ct, exp, db.Now())
	return err
}

// Get returns "", false when missing or expired.
func Get(d *db.DB, name, scope string) (string, bool, error) {
	var iv, ct []byte
	var exp *int64
	err := d.QueryRow(`select iv, ct, expires_at from secrets where name = ? and scope = ?`, name, scope).Scan(&iv, &ct, &exp)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && exp != nil && *exp < db.Now()) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	g, err := aead()
	if err != nil {
		return "", false, err
	}
	pt, err := g.Open(nil, iv, ct, []byte(scope+"|"+name))
	if err != nil {
		return "", false, fmt.Errorf("decrypt %s/%s: %w", scope, name, err)
	}
	return string(pt), true, nil
}

// ForTask looks in the task's own scope first, then global.
func ForTask(d *db.DB, name string, taskID int64) (string, bool, error) {
	if v, ok, err := Get(d, name, TaskScope(taskID)); ok || err != nil {
		return v, ok, err
	}
	return Get(d, name, "global")
}

type Info struct {
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	ExpiresAt *int64 `json:"expires_at"`
}

func List(d *db.DB) ([]Info, error) {
	rows, err := d.Query(`select name, scope, expires_at from secrets order by scope, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Info
	for rows.Next() {
		var i Info
		if err := rows.Scan(&i.Name, &i.Scope, &i.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func Delete(d *db.DB, name, scope string) error {
	_, err := d.Exec(`delete from secrets where name = ? and scope = ?`, name, scope)
	return err
}

// Exists reports whether a secret is stored, without decrypting its value.
func Exists(d *db.DB, name, scope string) (bool, error) {
	var n int
	err := d.QueryRow(`select count(*) from secrets where name = ? and scope = ?`, name, scope).Scan(&n)
	return n > 0, err
}

var HandleRE = regexp.MustCompile(`\{\{secret:([A-Za-z0-9_.-]+)\}\}`)

// EnvName maps a secret handle to an environment variable. A short hash of the original name keeps
// names that differ only in punctuation from colliding after sanitizing (api-key vs api.key).
func EnvName(name string) string {
	sum := sha256.Sum256([]byte(name))
	safe := strings.ToUpper(regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(name, "_"))
	return "CODE418_SECRET_" + safe + "_" + hex.EncodeToString(sum[:4])
}

// Redact replaces verbatim occurrences of secret values. It does not catch transformed leaks (base64, split output).
// Longer values go first so a secret that is a prefix of another cannot leave the longer value's tail visible.
func Redact(s string, values map[string]string) string {
	names := make([]string, 0, len(values))
	for name := range values {
		if len(values[name]) >= 4 {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool { return len(values[names[i]]) > len(values[names[j]]) })
	for _, name := range names {
		s = strings.ReplaceAll(s, values[name], "[secret:"+name+"]")
	}
	return s
}

func HashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func NewToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
