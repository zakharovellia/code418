// Package db is the SQLite store. At runtime only the core writes; CLI admin commands write rarely (busy_timeout covers it).
package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"code418/internal/config"

	_ "modernc.org/sqlite"
)

const schema = `
create table if not exists tasks (
  id integer primary key, repo text not null, title text not null, body text not null default '',
  priority integer not null default 2, state text not null default 'queued',
  budget_usd real not null default 2, spent_usd real not null default 0, parent_id integer,
  source text not null default 'cli', external_id text, attempts integer not null default 0,
  model_tier integer not null default 0, branch text, worktree text, last_report text, merged_sha text,
  created_at integer not null, updated_at integer not null
);
create unique index if not exists tasks_ext on tasks(source, external_id) where external_id is not null;
create table if not exists sessions (
  id text primary key, task_id integer, role text not null, model text not null, jsonl_path text not null,
  state text not null default 'running', pid integer, tokens_in integer not null default 0, tokens_out integer not null default 0,
  cost_usd real not null default 0, heartbeat_at integer, ttl_s integer not null default 30,
  created_at integer not null, updated_at integer not null
);
create table if not exists questions (
  id integer primary key, task_id integer not null, session_id text not null, kind text not null, text text not null,
  options_json text not null default '[]', recommendation text, secret_name text, tool_use_id text,
  answer text, state text not null default 'open', created_at integer not null, answered_at integer
);
create table if not exists events (
  id integer primary key, ts integer not null, task_id integer, session_id text, kind text not null, text text not null default ''
);
create index if not exists events_session on events(session_id, id);
create table if not exists usage_log (
  id integer primary key, ts integer not null, session_id text, cost_usd real not null default 0
);
create index if not exists usage_ts on usage_log(ts);
create table if not exists secrets (
  id integer primary key, name text not null, scope text not null, iv blob not null, ct blob not null,
  expires_at integer, created_at integer not null, unique(name, scope)
);
create table if not exists skills (
  name text primary key, source text not null, dir text not null, description text not null,
  model_invocable integer not null default 1, roles_json text not null default '["coordinator","worker"]'
);
create table if not exists tokens (name text primary key, hash text not null, admin integer not null default 0, created_at integer not null);
create table if not exists attachments (
  id integer primary key, token text not null unique, name text not null, size integer not null,
  mime text not null default '', task_id integer, created_at integer not null
);
create index if not exists attachments_task on attachments(task_id);
`

type DB struct{ *sql.DB }

func Open() (*DB, error) {
	if err := config.EnsureDirs(); err != nil {
		return nil, err
	}
	return OpenPath(filepath.Join(config.DataDir(), "code418.db"))
}

func OpenPath(path string) (*DB, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(1) // one connection: writes are serialized, check-then-update is race-free inside the core
	if _, err := d.Exec(schema); err != nil {
		return nil, err
	}
	return &DB{d}, nil
}

func Now() int64 { return time.Now().UnixMilli() }

// ---- tasks

type Task struct {
	ID         int64   `json:"id"`
	Key        string  `json:"key"`
	Repo       string  `json:"repo"`
	Title      string  `json:"title"`
	Body       string  `json:"body"`
	Priority   int     `json:"priority"`
	State      string  `json:"state"`
	BudgetUSD  float64 `json:"budget_usd"`
	SpentUSD   float64 `json:"spent_usd"`
	ParentID   *int64  `json:"-"`
	ParentKey  *string `json:"parent_key"`
	Source     string  `json:"source"`
	ExternalID *string `json:"external_id"`
	Attempts   int     `json:"attempts"`
	ModelTier  int     `json:"model_tier"`
	Branch     *string `json:"branch"`
	Worktree   *string `json:"-"`
	LastReport *string `json:"last_report"`
	MergedSHA  *string `json:"merged_sha"`
	CreatedAt  int64   `json:"created_at"`
	UpdatedAt  int64   `json:"updated_at"`

	// Attachments is filled only by Task/TaskByKey; Tasks leaves it nil so bulk lists stay one query.
	Attachments      []Attachment `json:"attachments,omitempty"`
	AttachmentsCount int          `json:"attachments_count,omitempty"`
}

// Attachment is a read-only input file the operator uploaded for a task. Token names the stored copy
// under <DataDir>/attachments; task_id binds it to the task it was created for.
type Attachment struct {
	ID        int64  `json:"id"`
	Token     string `json:"-"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Mime      string `json:"mime,omitempty"`
	TaskID    *int64 `json:"-"`
	CreatedAt int64  `json:"created_at"`
}

func TaskKey(id int64) string { return fmt.Sprintf("T-%d", id) }

func ParseKey(key, prefix string) (int64, error) {
	return strconv.ParseInt(strings.TrimPrefix(strings.ToUpper(key), prefix+"-"), 10, 64)
}

const taskCols = `id, repo, title, body, priority, state, budget_usd, spent_usd, parent_id, source, external_id, attempts, model_tier, branch, worktree, last_report, merged_sha, created_at, updated_at,
	(select count(*) from attachments a where a.task_id = tasks.id)`

func scanTask(s interface{ Scan(...any) error }) (*Task, error) {
	t := &Task{}
	if err := s.Scan(&t.ID, &t.Repo, &t.Title, &t.Body, &t.Priority, &t.State, &t.BudgetUSD, &t.SpentUSD, &t.ParentID, &t.Source,
		&t.ExternalID, &t.Attempts, &t.ModelTier, &t.Branch, &t.Worktree, &t.LastReport, &t.MergedSHA, &t.CreatedAt, &t.UpdatedAt, &t.AttachmentsCount); err != nil {
		return nil, err
	}
	t.Key = TaskKey(t.ID)
	if t.ParentID != nil {
		k := TaskKey(*t.ParentID)
		t.ParentKey = &k
	}
	return t, nil
}

func (d *DB) Task(id int64) (*Task, error) {
	t, err := scanTask(d.QueryRow(`select `+taskCols+` from tasks where id = ?`, id))
	if err != nil {
		return nil, err
	}
	if t.Attachments, err = d.TaskAttachments(id); err != nil {
		return nil, err
	}
	return t, nil
}

func (d *DB) TaskByKey(key string) (*Task, error) {
	id, err := ParseKey(key, "T")
	if err != nil {
		return nil, fmt.Errorf("bad task key %q", key)
	}
	return d.Task(id)
}

func (d *DB) Tasks(where string, args ...any) ([]*Task, error) {
	rows, err := d.Query(`select `+taskCols+` from tasks `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type NewTask struct {
	Repo       string  `json:"repo"`
	Title      string  `json:"title"`
	Body       string  `json:"body"`
	Priority   int     `json:"priority"`
	BudgetUSD  float64 `json:"budget_usd"`
	ExternalID string  `json:"external_id"`
	ParentID   *int64  `json:"-"`
	Source     string  `json:"-"`

	AttachmentIDs []int64 `json:"attachment_ids"`
}

// ---- attachments

const attCols = `id, token, name, size, mime, task_id, created_at`

func scanAttachment(s interface{ Scan(...any) error }) (*Attachment, error) {
	a := &Attachment{}
	err := s.Scan(&a.ID, &a.Token, &a.Name, &a.Size, &a.Mime, &a.TaskID, &a.CreatedAt)
	return a, err
}

// TaskAttachments lists a task's files, oldest first.
func (d *DB) TaskAttachments(taskID int64) ([]Attachment, error) {
	rows, err := d.Query(`select `+attCols+` from attachments where task_id = ? order by id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attachment
	for rows.Next() {
		a, err := scanAttachment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// InsertTask is idempotent on (source, external_id): a retried API call gets the existing task and created=false.
func (d *DB) InsertTask(n NewTask) (*Task, bool, error) { return d.InsertTaskWith(n, nil) }

// InsertTaskWith binds attachment ids to a freshly created task. The idempotent path on
// (source, external_id) returns the existing task (created=false) and never rebinds attachments.
func (d *DB) InsertTaskWith(n NewTask, attachmentIDs []int64) (*Task, bool, error) {
	if n.Priority == 0 {
		n.Priority = 2
	}
	if n.Source == "" {
		n.Source = "cli"
	}
	var ext any
	if n.ExternalID != "" {
		ext = n.ExternalID
		if t, err := scanTask(d.QueryRow(`select `+taskCols+` from tasks where source = ? and external_id = ?`, n.Source, n.ExternalID)); err == nil {
			return t, false, nil
		}
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	ts := Now()
	r, err := tx.Exec(`insert into tasks (repo, title, body, priority, budget_usd, parent_id, source, external_id, created_at, updated_at)
		values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, n.Repo, n.Title, n.Body, n.Priority, n.BudgetUSD, n.ParentID, n.Source, ext, ts, ts)
	if err != nil {
		return nil, false, err
	}
	id, _ := r.LastInsertId()
	for _, aid := range attachmentIDs {
		res, err := tx.Exec(`update attachments set task_id = ? where id = ? and task_id is null`, id, aid)
		if err != nil {
			return nil, false, err
		}
		if k, _ := res.RowsAffected(); k != 1 {
			return nil, false, fmt.Errorf("attachment %d not found or already bound", aid)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	t, err := d.Task(id)
	return t, true, err
}

// SetTask updates the given columns. Column names come from code, never from input.
func (d *DB) SetTask(id int64, cols map[string]any) error {
	_, err := d.SetTaskIf(id, cols, "")
	return err
}

// SetTaskIf updates the columns only when the row's state equals expect (empty = no condition).
// The boolean reports whether the row was updated, which lets callers claim a transition atomically.
func (d *DB) SetTaskIf(id int64, cols map[string]any, expect string) (bool, error) {
	if len(cols) == 0 {
		return false, nil
	}
	var sets []string
	var args []any
	for k, v := range cols {
		sets = append(sets, k+" = ?")
		args = append(args, v)
	}
	q := `update tasks set ` + strings.Join(sets, ", ") + `, updated_at = ? where id = ?`
	args = append(args, Now(), id)
	if expect != "" {
		q += ` and state = ?`
		args = append(args, expect)
	}
	r, err := d.Exec(q, args...)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n == 1, nil
}

// ---- sessions

type Session struct {
	ID          string  `json:"session_id"`
	TaskID      *int64  `json:"-"`
	Role        string  `json:"role"`
	Model       string  `json:"model"`
	JSONLPath   string  `json:"-"`
	State       string  `json:"state"` // running | hibernated | done | killed
	PID         *int64  `json:"pid"`
	TokensIn    int64   `json:"tokens_in"`
	TokensOut   int64   `json:"tokens_out"`
	CostUSD     float64 `json:"cost_usd"`
	HeartbeatAt *int64  `json:"-"`
	TTLs        int64   `json:"-"`
	CreatedAt   int64   `json:"started_at"`
	UpdatedAt   int64   `json:"-"`
}

const sessCols = `id, task_id, role, model, jsonl_path, state, pid, tokens_in, tokens_out, cost_usd, heartbeat_at, ttl_s, created_at, updated_at`

func scanSession(s interface{ Scan(...any) error }) (*Session, error) {
	x := &Session{}
	err := s.Scan(&x.ID, &x.TaskID, &x.Role, &x.Model, &x.JSONLPath, &x.State, &x.PID, &x.TokensIn, &x.TokensOut, &x.CostUSD, &x.HeartbeatAt, &x.TTLs, &x.CreatedAt, &x.UpdatedAt)
	return x, err
}

func (d *DB) Session(id string) (*Session, error) {
	return scanSession(d.QueryRow(`select `+sessCols+` from sessions where id = ?`, id))
}

func (d *DB) Sessions(where string, args ...any) ([]*Session, error) {
	rows, err := d.Query(`select `+sessCols+` from sessions `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) InsertSession(s *Session) error {
	ts := Now()
	_, err := d.Exec(`insert into sessions (id, task_id, role, model, jsonl_path, state, ttl_s, heartbeat_at, created_at, updated_at) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, s.TaskID, s.Role, s.Model, s.JSONLPath, s.State, s.TTLs, ts, ts, ts)
	return err
}

func (d *DB) SetSession(id string, cols map[string]any) error {
	var sets []string
	var args []any
	for k, v := range cols {
		sets = append(sets, k+" = ?")
		args = append(args, v)
	}
	args = append(args, Now(), id)
	_, err := d.Exec(`update sessions set `+strings.Join(sets, ", ")+`, updated_at = ? where id = ?`, args...)
	return err
}

// ---- questions

type Question struct {
	ID             int64    `json:"-"`
	Key            string   `json:"key"`
	TaskID         int64    `json:"-"`
	TaskKey        string   `json:"task_key"`
	SessionID      string   `json:"session_id"`
	Kind           string   `json:"kind"` // decision | secret | budget | failed
	Text           string   `json:"text"`
	Options        []string `json:"options"`
	Recommendation *string  `json:"recommendation"`
	SecretName     *string  `json:"secret_name"`
	ToolUseID      *string  `json:"-"`
	Answer         *string  `json:"-"`
	State          string   `json:"state"`
	CreatedAt      int64    `json:"created_at"`
}

const qCols = `id, task_id, session_id, kind, text, options_json, recommendation, secret_name, tool_use_id, answer, state, created_at`

func scanQ(s interface{ Scan(...any) error }) (*Question, error) {
	q := &Question{}
	var opts string
	if err := s.Scan(&q.ID, &q.TaskID, &q.SessionID, &q.Kind, &q.Text, &opts, &q.Recommendation, &q.SecretName, &q.ToolUseID, &q.Answer, &q.State, &q.CreatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(opts), &q.Options)
	if q.Options == nil {
		q.Options = []string{}
	}
	q.Key = fmt.Sprintf("Q-%d", q.ID)
	q.TaskKey = TaskKey(q.TaskID)
	return q, nil
}

func (d *DB) Questions(where string, args ...any) ([]*Question, error) {
	rows, err := d.Query(`select `+qCols+` from questions `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Question
	for rows.Next() {
		q, err := scanQ(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (d *DB) QuestionByKey(key string) (*Question, error) {
	id, err := ParseKey(key, "Q")
	if err != nil {
		return nil, fmt.Errorf("bad question key %q", key)
	}
	return scanQ(d.QueryRow(`select `+qCols+` from questions where id = ?`, id))
}

// ClaimQuestion moves a question from open to answering. Only one concurrent answer wins.
func (d *DB) ClaimQuestion(id int64) (bool, error) {
	r, err := d.Exec(`update questions set state = 'answering' where id = ? and state = 'open'`, id)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n == 1, nil
}

// ReopenQuestion releases a claim when the answer could not be applied.
func (d *DB) ReopenQuestion(id int64) error {
	_, err := d.Exec(`update questions set state = 'open' where id = ? and state in ('answering','answered')`, id)
	return err
}

func (d *DB) InsertQuestion(q *Question) (*Question, error) {
	opts, _ := json.Marshal(q.Options)
	r, err := d.Exec(`insert into questions (task_id, session_id, kind, text, options_json, recommendation, secret_name, tool_use_id, created_at) values (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		q.TaskID, q.SessionID, q.Kind, q.Text, string(opts), q.Recommendation, q.SecretName, q.ToolUseID, Now())
	if err != nil {
		return nil, err
	}
	id, _ := r.LastInsertId()
	return scanQ(d.QueryRow(`select `+qCols+` from questions where id = ?`, id))
}

// ---- events (append-only log; panels and metrics are built from it)

type Event struct {
	ID        int64   `json:"id"`
	TS        int64   `json:"ts"`
	TaskID    *int64  `json:"-"`
	TaskKey   *string `json:"task_key"`
	SessionID *string `json:"session_id"`
	Kind      string  `json:"kind"`
	Text      string  `json:"text"`
}

// PruneEvents deletes log rows and finished sessions older than the retention window.
func (d *DB) PruneEvents(days int) (int64, error) {
	cut := Now() - int64(days)*24*3600*1000
	r, err := d.Exec(`delete from events where ts < ?`, cut)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	if _, err := d.Exec(`delete from usage_log where ts < ?`, cut); err != nil {
		return n, err
	}
	if _, err := d.Exec(`delete from sessions where state in ('done','killed') and updated_at < ?`, cut); err != nil {
		return n, err
	}
	return n, nil
}

func (d *DB) AddUsage(sessionID string, cost float64) error {
	_, err := d.Exec(`insert into usage_log (ts, session_id, cost_usd) values (?, ?, ?)`, Now(), sessionID, cost)
	return err
}

func (d *DB) SpentSince(ts int64) float64 {
	var spent float64
	_ = d.QueryRow(`select coalesce(sum(cost_usd), 0) from usage_log where ts >= ?`, ts).Scan(&spent)
	return spent
}

func (d *DB) AddEvent(taskID *int64, sessionID string, kind, text string) (*Event, error) {
	var sid any
	if sessionID != "" {
		sid = sessionID
	}
	ts := Now()
	r, err := d.Exec(`insert into events (ts, task_id, session_id, kind, text) values (?, ?, ?, ?, ?)`, ts, taskID, sid, kind, text)
	if err != nil {
		return nil, err
	}
	id, _ := r.LastInsertId()
	e := &Event{ID: id, TS: ts, TaskID: taskID, Kind: kind, Text: text}
	if sessionID != "" {
		e.SessionID = &sessionID
	}
	if taskID != nil {
		k := TaskKey(*taskID)
		e.TaskKey = &k
	}
	return e, nil
}

func (d *DB) Events(sessionID string, limit int) ([]*Event, error) {
	return d.events(sessionID, 0, limit)
}

// EventsAfter returns events for a session with id greater than after, oldest first. It is the catch-up
// path for a client that detected a gap in the SSE stream.
func (d *DB) EventsAfter(sessionID string, after int64, limit int) ([]*Event, error) {
	return d.events(sessionID, after, limit)
}

func (d *DB) events(sessionID string, after int64, limit int) ([]*Event, error) {
	q := `select id, ts, task_id, session_id, kind, text from events`
	var args []any
	var where []string
	if sessionID != "" {
		where = append(where, `session_id = ?`)
		args = append(args, sessionID)
	}
	if after > 0 {
		where = append(where, `id > ?`)
		args = append(args, after)
	}
	if len(where) > 0 {
		q += ` where ` + strings.Join(where, ` and `)
	}
	q += ` order by id desc limit ?`
	args = append(args, limit)
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		e := &Event{}
		if err := rows.Scan(&e.ID, &e.TS, &e.TaskID, &e.SessionID, &e.Kind, &e.Text); err != nil {
			return nil, err
		}
		if e.TaskID != nil {
			k := TaskKey(*e.TaskID)
			e.TaskKey = &k
		}
		out = append(out, e)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 { // oldest first
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}
