package cmd

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/178inaba/rdsh/internal/redash"
)

// savedQueryURL is where the query the fake saves is read in a browser:
// what create prints on success, and what a failed publish has to report.
func savedQueryURL(srv *httptest.Server) string {
	return fmt.Sprintf("%s/queries/%d", srv.URL, savedQueryID)
}

func TestQueryCreatePublishesAndPrintsURL(t *testing.T) {
	// The create answers with a result linked, so the URL really is the
	// whole output: both streams share one buffer here, and the notice an
	// unlinked create prints would count as a second line.
	f := &fakeServer{createLinksResult: true}
	srv := f.start(t)

	out, err := runRdsh(t, srv, "", "query", "create", "--name", "signups", "SELECT 1", "--data-source", "5")
	if err != nil {
		t.Fatalf("query create error = %v", err)
	}
	if want := savedQueryURL(srv) + "\n"; out != want {
		t.Errorf("output = %q, want %q and nothing else", out, want)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.created["name"] != "signups" || f.created["query"] != "SELECT 1" {
		t.Errorf("created query = %v, want the name and SQL that were passed", f.created)
	}
	if want := map[string]any{"is_draft": false}; fmt.Sprint(f.updated) != fmt.Sprint(want) {
		t.Errorf("publish body = %v, want %v", f.updated, want)
	}
}

// TestQueryCreateDraft covers the flag that keeps a query out of everyone
// else's list: the second call is what publishes, so --draft must skip it
// rather than send is_draft true (which is what the query already is).
func TestQueryCreateDraft(t *testing.T) {
	f := &fakeServer{createLinksResult: true}
	srv := f.start(t)

	out, err := runRdsh(t, srv, "", "query", "create", "--name", "part", "--draft", "SELECT 1", "--data-source", "5")
	if err != nil {
		t.Fatalf("query create --draft error = %v", err)
	}
	if want := savedQueryURL(srv) + "\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updated != nil {
		t.Errorf("publish body = %v, want no publish request at all", f.updated)
	}
}

// TestQueryCreateNoticesAnEmptyPage covers what this command used to report
// as an unqualified success: a query saved on a Redash that links no result
// as it saves opens empty, and nothing said so. The URL is still the whole
// of stdout and the run still succeeds — the page is what is missing, not
// the query.
func TestQueryCreateNoticesAnEmptyPage(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5")
	if err != nil {
		t.Fatalf("query create error = %v", err)
	}
	if want := savedQueryURL(srv) + "\n"; out != want {
		t.Errorf("stdout = %q, want %q and nothing else", out, want)
	}
	assertRefreshNotice(t, errOut)
}

// TestQueryCreateLinkedResultIsSilent is the other half: a create that comes
// back with a result on the page has nothing to report, so the notice must
// not fire for everyone on a current Redash.
func TestQueryCreateLinkedResultIsSilent(t *testing.T) {
	f := &fakeServer{createLinksResult: true}
	srv := f.start(t)

	_, errOut, err := runRdshSplit(t, srv, "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5")
	if err != nil {
		t.Fatalf("query create error = %v", err)
	}
	assertNoNote(t, errOut)
}

// TestQueryCreateDraftNoticesAnEmptyPage pins that the notice is not about
// publishing: a draft is saved to be referenced as query_<id>, which needs a
// result just as much as a page a colleague opens does.
func TestQueryCreateDraftNoticesAnEmptyPage(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, errOut, err := runRdshSplit(t, srv, "query", "create", "--name", "part", "--draft", "SELECT 1",
		"--data-source", "5")
	if err != nil {
		t.Fatalf("query create --draft error = %v", err)
	}
	assertRefreshNotice(t, errOut)
}

// assertRefreshNotice checks the one thing a caller can act on: the command
// that fills the page, named with the query's own ID.
func assertRefreshNotice(t *testing.T, errOut string) {
	t.Helper()
	if want := fmt.Sprintf("rdsh query refresh %d", savedQueryID); !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to name %q", errOut, want)
	}
}

// TestQueryCreateRefreshFillsThePage covers the flag that makes the page
// open with data whatever the server does with the link: the saved query is
// executed once, so there is nothing left to report on stderr. The rows the
// execution produced stay unprinted — create's stdout is the URL alone.
func TestQueryCreateRefreshFillsThePage(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5", "--refresh")
	if err != nil {
		t.Fatalf("query create --refresh error = %v", err)
	}
	if want := savedQueryURL(srv) + "\n"; out != want {
		t.Errorf("stdout = %q, want %q and nothing else", out, want)
	}
	assertNoNote(t, errOut)

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refreshed == nil {
		t.Error("the query was never executed, want --refresh to execute it")
	}
	if f.updated == nil {
		t.Error("no publish request arrived, want the refresh to follow one")
	}
}

// TestQueryCreateRefreshExecutesEvenWhenLinked pins that the flag does not
// look before it executes. Skipping the execution when the create already
// linked a result would make what --refresh costs depend on the server's
// version, which is the one thing a caller passing it must not have to
// reason about.
func TestQueryCreateRefreshExecutesEvenWhenLinked(t *testing.T) {
	f := &fakeServer{createLinksResult: true}
	srv := f.start(t)

	_, _, err := runRdshSplit(t, srv, "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5", "--refresh")
	if err != nil {
		t.Fatalf("query create --refresh error = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refreshed == nil {
		t.Error("the query was never executed, want --refresh to execute whenever it is given")
	}
}

// TestQueryCreateRefreshSendsTheStoredDefaults pins what the execution runs
// with: Redash fails an execution that leaves a placeholder unfilled, and
// the defaults the create just saved are the values the query page itself
// would use.
func TestQueryCreateRefreshSendsTheStoredDefaults(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, _, err := runRdshSplit(t, srv, "query", "create", "--name", "signups", "SELECT {{days}}",
		"--data-source", "5", "--param-default", "days=7", "--refresh")
	if err != nil {
		t.Fatalf("query create --refresh error = %v", err)
	}
	assertRefreshedWith(t, f, map[string]any{"days": "7"})
}

// TestQueryCreateDraftRefresh covers the combination a query saved to be
// referenced as query_<id> needs: nothing is published, and the page is
// filled all the same.
func TestQueryCreateDraftRefresh(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, errOut, err := runRdshSplit(t, srv, "query", "create", "--name", "part", "--draft", "SELECT 1",
		"--data-source", "5", "--refresh")
	if err != nil {
		t.Fatalf("query create --draft --refresh error = %v", err)
	}
	assertNoNote(t, errOut)

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updated != nil {
		t.Errorf("publish body = %v, want no publish request at all", f.updated)
	}
	if f.refreshed == nil {
		t.Error("the query was never executed, want --refresh to execute it")
	}
}

// TestQueryCreateRefreshFailureReportsTheQuery covers the second case that
// exits 1 rather than 124: the query is saved by the time the refresh runs,
// so the URL and the command that fills the page have to reach the caller,
// and stdout must stay empty so nothing reads as a finished create.
func TestQueryCreateRefreshFailureReportsTheQuery(t *testing.T) {
	f := &fakeServer{missingParameter: true}
	srv := f.start(t)

	out, _, err := runRdshSplit(t, srv, "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5", "--refresh")
	if err == nil {
		t.Fatalf("output = %q, want a reported failure", out)
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing", out)
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want an ordinary failure rather than a timeout", err)
	}
	assertRefreshReport(t, err, srv)
}

// TestQueryCreateRefreshTimeoutIsNotATimeout pins the same exception for a
// refresh the --timeout cut off, the way the publish step is pinned: 124
// would tell an agent to re-run as is, and re-running create saves the query
// twice.
func TestQueryCreateRefreshTimeoutIsNotATimeout(t *testing.T) {
	f := &fakeServer{neverDone: true}
	srv := f.start(t)

	// Everything before the execution answers at once, so only the job that
	// never finishes can reach the deadline.
	out, _, err := runRdshSplit(t, srv, "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5", "--refresh", "--timeout", "50ms")
	if err == nil {
		t.Fatalf("output = %q, want a reported failure", out)
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want exit 1 rather than the timeout code", err)
	}
	assertRefreshReport(t, err, srv)
}

// assertRefreshReport checks what a caller needs to recover from a create
// whose refresh failed: that the query exists, where, and what fills it.
func assertRefreshReport(t *testing.T, err error, srv *httptest.Server) {
	t.Helper()
	assertReportsTheQuery(t, err, srv)
	assertRefreshNotice(t, err.Error())
}

// TestQueryCreateSQLChannels checks that create takes SQL through the same
// three channels as run, with the same conflict rule.
func TestQueryCreateSQLChannels(t *testing.T) {
	file := filepath.Join(t.TempDir(), "q.sql")
	if err := os.WriteFile(file, []byte("SELECT 'from file'"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		stdin   string
		args    []string
		wantSQL string
		wantErr string
	}{
		{name: "argument", args: []string{"SELECT 'from arg'"}, wantSQL: "SELECT 'from arg'"},
		{name: "file", args: []string{"-f", file}, wantSQL: "SELECT 'from file'"},
		{name: "stdin", stdin: "SELECT 'from stdin'", wantSQL: "SELECT 'from stdin'"},
		{name: "argument and file conflict", args: []string{"SELECT 1", "-f", file}, wantErr: "-f"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			args := append([]string{"query", "create", "--name", "n"}, tt.args...)
			_, err := runRdsh(t, srv, tt.stdin, append(args, "--data-source", "5")...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one mentioning %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("query create error = %v", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.created["query"] != tt.wantSQL {
				t.Errorf("created query = %v, want SQL %q", f.created, tt.wantSQL)
			}
		})
	}
}

func TestQueryCreateRequiresName(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "create", "SELECT 1", "--data-source", "5")
	if err == nil || !strings.Contains(err.Error(), "--name") {
		t.Fatalf("error = %v, want an error naming --name", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.created != nil {
		t.Errorf("created query = %v, want nothing saved", f.created)
	}
}

// TestQueryCreatePublishFailureReportsDraft covers the deliberate exception
// to the exit code contract: a create that saved the query but could not
// publish it must report the URL, because the query exists and re-running
// create would save a second one.
func TestQueryCreatePublishFailureReportsDraft(t *testing.T) {
	f := &fakeServer{rejectUpdate: true}
	srv := f.start(t)

	out, err := runRdsh(t, srv, "", "query", "create", "--name", "signups", "SELECT 1", "--data-source", "5")
	if err == nil {
		t.Fatalf("output = %q, want a reported failure", out)
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want an ordinary failure rather than a timeout", err)
	}
	assertUnpublishedReport(t, err, srv)
}

// TestQueryCreateTimeoutIsATimeout pins the ordinary half of the exit code
// contract for create: a deadline that stops the save itself is reported as
// a timeout, so an agent re-runs with a longer one. Nothing was saved, or
// it was and its ID never arrived, so there is nothing else to report.
func TestQueryCreateTimeoutIsATimeout(t *testing.T) {
	f := &fakeServer{hangCreate: true}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5", "--timeout", "50ms")
	if !errors.Is(err, errTimeout) {
		t.Fatalf("error = %v, want errTimeout", err)
	}
}

// TestQueryCreateDataSourceLookupTimeout covers create's half of the gap
// run's lookup had: resolving a --data-source name is a server call, so a
// deadline that expires in it is a timeout. Only the code is checked here —
// the message and the untouched ID path are pinned in
// TestRunDataSourceLookupTimeout, since both commands resolve the name
// through the same call.
func TestQueryCreateDataSourceLookupTimeout(t *testing.T) {
	f := &fakeServer{hangList: true}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "warehouse", "--timeout", "50ms")
	if !errors.Is(err, errTimeout) {
		t.Fatalf("error = %v, want errTimeout", err)
	}
}

// TestQueryCreatePublishTimeoutIsNotATimeout pins the same exception for a
// publish the --timeout cut off: 124 would tell an agent to re-run as is,
// and re-running create saves the query twice.
func TestQueryCreatePublishTimeoutIsNotATimeout(t *testing.T) {
	f := &fakeServer{hangUpdate: true}
	srv := f.start(t)

	// The create before it answers at once, so only the parked publish can
	// reach the deadline.
	out, err := runRdsh(t, srv, "", "query", "create", "--name", "signups", "SELECT 1",
		"--data-source", "5", "--timeout", "50ms")
	if err == nil {
		t.Fatalf("output = %q, want a reported failure", out)
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want exit 1 rather than the timeout code", err)
	}
	assertUnpublishedReport(t, err, srv)
}

// assertUnpublishedReport checks what a caller needs to recover from a
// create whose publish failed: that the query exists as a draft, and where.
func assertUnpublishedReport(t *testing.T, err error, srv *httptest.Server) {
	t.Helper()
	assertReportsTheQuery(t, err, srv)
	if !strings.Contains(err.Error(), "draft") {
		t.Errorf("error = %v, want it to say the query remains a draft", err)
	}
}

// assertReportsTheQuery checks the half both create failures share: the
// query was saved, so its URL has to reach the caller rather than leaving
// them to re-run a command that would save a second one.
func assertReportsTheQuery(t *testing.T, err error, srv *httptest.Server) {
	t.Helper()
	if url := savedQueryURL(srv); !strings.Contains(err.Error(), url) {
		t.Errorf("error = %v, want the query URL %s", err, url)
	}
}

// TestQueryGroupArguments covers what this group does with something that
// is not one of its subcommands: the root's help override reports it, and
// the failure reaches a caller as an error rather than as the nil cobra
// returns for it. What makes it worth pinning here as well as in
// execute_test.go is the pre-rename `rdsh query "SELECT 1"` — the rename
// deliberately left no alias and no migration hint, so an old call has to
// fail rather than quietly do nothing.
func TestQueryGroupArguments(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr []string // every one of these appears in the error
	}{
		{name: "no arguments prints help", args: []string{"query"}},
		{
			name:    "mistyped subcommand",
			args:    []string{"query", "creat"},
			wantErr: []string{"unknown command", "Did you mean this?", "create"},
		},
		{
			// Nothing this far from a subcommand name yields a candidate.
			name:    "pre-rename invocation",
			args:    []string{"query", "SELECT 1"},
			wantErr: []string{"unknown command"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No server: none of these resolves a connection.
			out, err := runRdsh(t, nil, "", tt.args...)
			if len(tt.wantErr) == 0 {
				if err != nil {
					t.Fatalf("error = %v, want the group's help", err)
				}
				if !strings.Contains(out, "create") {
					t.Errorf("output = %q, want the help listing the subcommands", out)
				}
				return
			}
			if err == nil {
				t.Fatalf("error = nil, want one mentioning %s", tt.wantErr[0])
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want one mentioning %s", err, want)
				}
			}
		})
	}
}

// TestResolveQueryID covers the argument both update and show take: an ID,
// or the URL a browser copied from the address bar. The prefix has to
// match through /queries/ rather than the base URL alone, or a lookalike
// host would send an update to another instance.
func TestResolveQueryID(t *testing.T) {
	const base = "https://redash.example.com"
	tests := []struct {
		name    string
		arg     string
		base    string
		want    int
		wantErr bool
	}{
		{name: "id", arg: "7", want: 7},
		{name: "url", arg: base + "/queries/7", want: 7},
		{name: "url with trailing segment", arg: base + "/queries/7/source", want: 7},
		{name: "url with query string and fragment", arg: base + "/queries/7?p_x=1#fragment", want: 7},
		{name: "base URL with a trailing slash", arg: base + "/queries/7", base: base + "/", want: 7},
		{name: "another instance", arg: "https://redash.other.test/queries/7", wantErr: true},
		{name: "lookalike host", arg: base + ".evil.test/queries/7", wantErr: true},
		{name: "another resource", arg: base + "/dashboards/7", wantErr: true},
		{name: "non-numeric id", arg: base + "/queries/mine", wantErr: true},
		{name: "no id at all", arg: base + "/queries/", wantErr: true},
		{name: "empty", arg: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := tt.base
			if b == "" {
				b = base
			}
			got, err := resolveQueryID(tt.arg, redash.NewClient(b, "k"))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolveQueryID(%q) = %d, want an error", tt.arg, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveQueryID(%q) error = %v", tt.arg, err)
			}
			if got != tt.want {
				t.Errorf("resolveQueryID(%q) = %d, want %d", tt.arg, got, tt.want)
			}
		})
	}
}

// TestQueryUpdateFields checks that each field can be changed on its own and
// in combination, and that the request carries nothing else: an update that
// also sent the fields it was not asked to change would overwrite an edit
// made in the Redash UI since the query was read. The version comes with
// every one of them, which is what makes such an edit fail the update
// instead of being lost.
func TestQueryUpdateFields(t *testing.T) {
	file := filepath.Join(t.TempDir(), "q.sql")
	if err := os.WriteFile(file, []byte("SELECT 'from file'"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		want map[string]any
	}{
		{name: "name", args: []string{"--name", "renamed"}, want: map[string]any{"name": "renamed"}},
		{
			name: "description",
			args: []string{"--description", "why it exists"},
			want: map[string]any{"description": "why it exists"},
		},
		{
			name: "description cleared",
			args: []string{"--description", ""},
			want: map[string]any{"description": ""},
		},
		{name: "sql from an argument", args: []string{"SELECT 2"}, want: map[string]any{"query": "SELECT 2"}},
		{name: "sql from a file", args: []string{"-f", file}, want: map[string]any{"query": "SELECT 'from file'"}},
		{name: "publish", args: []string{"--publish"}, want: map[string]any{"is_draft": false}},
		{name: "draft", args: []string{"--draft"}, want: map[string]any{"is_draft": true}},
		{
			name: "several at once",
			args: []string{"SELECT 2", "--name", "renamed", "--publish"},
			want: map[string]any{"query": "SELECT 2", "name": "renamed", "is_draft": false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			out, err := runRdsh(t, srv, "", append([]string{"query", "update", "7"}, tt.args...)...)
			if err != nil {
				t.Fatalf("query update error = %v", err)
			}
			if want := savedQueryURL(srv) + "\n"; out != want {
				t.Errorf("output = %q, want %q and nothing else", out, want)
			}

			want := map[string]any{"version": float64(savedQueryVersion)}
			maps.Copy(want, tt.want)
			f.mu.Lock()
			defer f.mu.Unlock()
			if !reflect.DeepEqual(f.updated, want) {
				t.Errorf("update body = %v, want %v", f.updated, want)
			}
		})
	}
}

// TestQueryUpdateTarget covers the URL form end to end: the ID reaches the
// server, and a URL on another instance is refused before anything is sent.
// The parsing itself is covered by TestResolveQueryID.
func TestQueryUpdateTarget(t *testing.T) {
	t.Run("url", func(t *testing.T) {
		f := &fakeServer{}
		srv := f.start(t)

		if _, err := runRdsh(t, srv, "", "query", "update", savedQueryURL(srv), "--name", "renamed"); err != nil {
			t.Fatalf("query update error = %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.updated["name"] != "renamed" {
			t.Errorf("update body = %v, want the new name", f.updated)
		}
	})

	t.Run("another instance", func(t *testing.T) {
		f := &fakeServer{}
		srv := f.start(t)

		_, err := runRdsh(t, srv, "", "query", "update", "https://redash.other.test/queries/7", "--name", "renamed")
		if err == nil {
			t.Fatal("error = nil, want a URL on another instance refused")
		}
		if errors.Is(err, errTimeout) {
			t.Errorf("error = %v, want an ordinary failure", err)
		}
		assertNothingSent(t, f)
	})
}

// TestQueryUpdateWithoutChanges covers the invocation that has nothing to
// do: it has to fail rather than send an empty update, which Redash would
// accept as a no-op and which would read as a successful edit.
func TestQueryUpdateWithoutChanges(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "update", "7")
	if err == nil {
		t.Fatal("error = nil, want an update with nothing to change refused")
	}
	assertNothingSent(t, f)
}

// TestQueryUpdateSQLChannels pins the two ways SQL is passed and the one
// that deliberately is not. Unlike run and create, update does not fall back
// to stdin: SQL is optional here, and an agent's stdin is always non-TTY, so
// that fallback would turn whatever happened to be piped in into the query.
func TestQueryUpdateSQLChannels(t *testing.T) {
	file := filepath.Join(t.TempDir(), "q.sql")
	if err := os.WriteFile(file, []byte("SELECT 'from file'"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("argument and file conflict", func(t *testing.T) {
		f := &fakeServer{}
		srv := f.start(t)

		_, err := runRdsh(t, srv, "", "query", "update", "7", "SELECT 2", "-f", file)
		if err == nil || !strings.Contains(err.Error(), "-f") {
			t.Fatalf("error = %v, want one mentioning -f", err)
		}
		assertNothingSent(t, f)
	})

	t.Run("stdin is ignored", func(t *testing.T) {
		f := &fakeServer{}
		srv := f.start(t)

		if _, err := runRdsh(t, srv, "SELECT 'from stdin'", "query", "update", "7", "--name", "renamed"); err != nil {
			t.Fatalf("query update error = %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, ok := f.updated["query"]; ok {
			t.Errorf("update body = %v, want no query key: stdin is not a SQL source here", f.updated)
		}
	})
}

// TestQueryUpdateRejectsEmptyValues covers the two fields where sending an
// empty value would destroy something rather than edit it. An unset shell
// variable is all it takes to ask for that by accident, so both are refused
// before anything reaches the server. --description is deliberately not
// among them: clearing it is a real edit, covered by TestQueryUpdateFields.
func TestQueryUpdateRejectsEmptyValues(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.sql")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "empty name", args: []string{"--name", ""}, wantErr: "--name"},
		{name: "empty sql argument", args: []string{""}, wantErr: "empty"},
		{name: "empty sql file", args: []string{"-f", empty}, wantErr: "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			_, err := runRdsh(t, srv, "", append([]string{"query", "update", "7"}, tt.args...)...)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one mentioning %s", err, tt.wantErr)
			}
			assertNothingSent(t, f)
		})
	}
}

// TestQueryUpdatePublishAndDraftConflict covers the two flags that set the
// same field in opposite directions.
func TestQueryUpdatePublishAndDraftConflict(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "update", "7", "--publish", "--draft")
	if err == nil {
		t.Fatal("error = nil, want --publish and --draft together refused")
	}
	for _, flag := range []string{"publish", "draft"} {
		if !strings.Contains(err.Error(), flag) {
			t.Errorf("error = %v, want it to name --%s", err, flag)
		}
	}
	assertNothingSent(t, f)
}

// TestQueryUpdateVersionConflict covers a query edited elsewhere between the
// read and the write: the update is refused rather than overwriting that
// edit, and the failure has to say so, because re-running the same command
// unchanged would keep failing.
func TestQueryUpdateVersionConflict(t *testing.T) {
	f := &fakeServer{conflict: true}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "update", "7", "--name", "renamed")
	if err == nil {
		t.Fatal("error = nil, want the conflict reported")
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want an ordinary failure rather than a timeout", err)
	}
	if !strings.Contains(err.Error(), "changed on the server") {
		t.Errorf("error = %v, want it to say the query changed on the server", err)
	}
}

// TestQueryUpdateTimeoutIsATimeout pins update against create's exception:
// an update is a single write, so a deadline that cuts off either call
// leaves the query as it was and re-running is safe — which is exactly what
// exit code 124 tells an agent to do.
func TestQueryUpdateTimeoutIsATimeout(t *testing.T) {
	tests := []struct {
		name   string
		server *fakeServer
	}{
		{name: "reading the query", server: &fakeServer{hangGet: true}},
		{name: "writing the update", server: &fakeServer{hangUpdate: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := tt.server.start(t)

			_, err := runRdsh(t, srv, "", "query", "update", "7", "--name", "renamed", "--timeout", "50ms")
			if !errors.Is(err, errTimeout) {
				t.Fatalf("error = %v, want errTimeout", err)
			}
		})
	}
}

// assertNothingSent checks that an invocation refused before any request was
// made left the saved query untouched.
func assertNothingSent(t *testing.T, f *fakeServer) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fetched {
		t.Error("the query was read, want the invocation refused before any request")
	}
	if f.updated != nil {
		t.Errorf("update body = %v, want no request at all", f.updated)
	}
}

// wantListHeader is the column order the listing prints. It is part of the
// agent-facing contract, so the tests pin the header rather than only the
// set of columns.
const wantListHeader = "id,name,is_draft,url"

// listRows splits a CSV listing into its header and data rows.
func listRows(t *testing.T, out string) (string, []string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) == 0 {
		t.Fatalf("output = %q, want at least a header", out)
	}
	return lines[0], lines[1:]
}

// assertNoNote checks that a command with nothing to qualify said nothing:
// a listing that showed everything, or a create that left a result on the
// query's page. Every note these commands write is a note about the run
// having fallen short, so an empty stderr is what "it did what it says"
// looks like.
func assertNoNote(t *testing.T, errOut string) {
	t.Helper()
	if errOut != "" {
		t.Errorf("stderr = %q, want nothing to qualify the run", errOut)
	}
}

// TestQueryList covers the default listing: the fixed column order, the
// default cap of 30 rows, and the URL column built from the ID.
func TestQueryList(t *testing.T) {
	f := &fakeServer{savedQueries: 3}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "list")
	if err != nil {
		t.Fatalf("query list error = %v", err)
	}
	assertNoNote(t, errOut)

	header, rows := listRows(t, out)
	if header != wantListHeader {
		t.Errorf("header = %q, want %q", header, wantListHeader)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %v, want 3", rows)
	}
	if want := fmt.Sprintf("1,query 1,true,%s/queries/1", srv.URL); rows[0] != want {
		t.Errorf("rows[0] = %q, want %q", rows[0], want)
	}
	if want := fmt.Sprintf("2,query 2,false,%s/queries/2", srv.URL); rows[1] != want {
		t.Errorf("rows[1] = %q, want %q", rows[1], want)
	}
}

// TestQueryListDefaultLimit pins the gh-style default of 30 rows, and that
// exceeding it is not an error.
func TestQueryListDefaultLimit(t *testing.T) {
	f := &fakeServer{savedQueries: 45}
	srv := f.start(t)

	out, _, err := runRdshSplit(t, srv, "query", "list")
	if err != nil {
		t.Fatalf("query list error = %v", err)
	}
	if _, rows := listRows(t, out); len(rows) != 30 {
		t.Errorf("rows = %d, want the default limit of 30", len(rows))
	}
}

// TestQueryListLimit covers raising and lowering the cap, including a limit
// above what the server holds.
func TestQueryListLimit(t *testing.T) {
	tests := []struct {
		name     string
		limit    string
		wantRows int
	}{
		{name: "below the default", limit: "2", wantRows: 2},
		{name: "above the default", limit: "40", wantRows: 40},
		{name: "above what the server holds", limit: "500", wantRows: 45},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQueries: 45}
			srv := f.start(t)

			out, _, err := runRdshSplit(t, srv, "query", "list", "--limit", tt.limit)
			if err != nil {
				t.Fatalf("query list error = %v", err)
			}
			if _, rows := listRows(t, out); len(rows) != tt.wantRows {
				t.Errorf("rows = %d, want %d", len(rows), tt.wantRows)
			}
		})
	}
}

// TestQueryListTarget covers what the positional argument and --mine change
// about the request: the search term becomes the API's q, and --mine picks
// the endpoint that serves only the caller's own queries.
func TestQueryListTarget(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantPath   string
		wantSearch string
	}{
		{name: "no filter", wantPath: "/api/queries"},
		{name: "search", args: []string{"signups"}, wantPath: "/api/queries", wantSearch: "signups"},
		{name: "mine", args: []string{"--mine"}, wantPath: "/api/queries/my"},
		{
			name:       "mine with a search",
			args:       []string{"signups", "--mine"},
			wantPath:   "/api/queries/my",
			wantSearch: "signups",
		},
		// An unset shell variable expands to an empty argument; listing
		// everything is the same answer the server gives for an empty q, and
		// unlike update's empty --name nothing is destroyed by it.
		{name: "empty search", args: []string{""}, wantPath: "/api/queries"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQueries: 2}
			srv := f.start(t)

			if _, err := runRdsh(t, srv, "", append([]string{"query", "list"}, tt.args...)...); err != nil {
				t.Fatalf("query list error = %v", err)
			}

			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.listed) != 1 {
				t.Fatalf("listing requests = %d, want 1", len(f.listed))
			}
			if got := f.listed[0].Path; got != tt.wantPath {
				t.Errorf("path = %q, want %q", got, tt.wantPath)
			}
			if got := f.listed[0].Query().Get("q"); got != tt.wantSearch {
				t.Errorf("q = %q, want %q", got, tt.wantSearch)
			}
		})
	}
}

// TestQueryListJSON covers the machine-readable format: an array of row
// objects carrying the same four fields, with the ID a number and the draft
// flag a boolean rather than the strings the CSV rendering produces.
func TestQueryListJSON(t *testing.T) {
	f := &fakeServer{savedQueries: 2}
	srv := f.start(t)

	out, _, err := runRdshSplit(t, srv, "query", "list", "--format", "json")
	if err != nil {
		t.Fatalf("query list error = %v", err)
	}

	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d, want 2", len(rows))
	}
	want := map[string]any{
		"id": float64(1), "name": "query 1", "is_draft": true,
		"url": srv.URL + "/queries/1",
	}
	if !reflect.DeepEqual(rows[0], want) {
		t.Errorf("rows[0] = %v, want %v", rows[0], want)
	}
}

// TestQueryListNoMatches covers the empty listing, which is a successful
// answer rather than a failure: the header alone in CSV, an empty array in
// JSON.
func TestQueryListNoMatches(t *testing.T) {
	tests := []struct {
		format string
		want   string
	}{
		{format: "csv", want: wantListHeader + "\n"},
		{format: "json", want: "[]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			out, errOut, err := runRdshSplit(t, srv, "query", "list", "nothing matches", "--format", tt.format)
			if err != nil {
				t.Fatalf("query list error = %v", err)
			}
			assertNoNote(t, errOut)
			if out != tt.want {
				t.Errorf("output = %q, want %q", out, tt.want)
			}
		})
	}
}

// TestQueryListTruncationNote covers the note a truncated listing carries.
// It has to be a note rather than a failure — the rows are still what was
// asked for — so the command succeeds, and it goes to stderr so stdout
// stays parseable as the listing alone. That it reaches the process's own
// stderr, and that the run still exits 0, is pinned end to end in
// execute_test.go.
func TestQueryListTruncationNote(t *testing.T) {
	f := &fakeServer{savedQueries: 45}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "list", "--limit", "10")
	if err != nil {
		t.Fatalf("query list error = %v", err)
	}
	if _, rows := listRows(t, out); len(rows) != 10 {
		t.Errorf("stdout rows = %d, want the 10 asked for and no note among them", len(rows))
	}
	// Both counts, so the note says how much was left rather than only that
	// something was.
	for _, want := range []string{"10", "45"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr = %q, want the note to carry %s", errOut, want)
		}
	}
}

// TestQueryListNoTruncationNote is the other half: a listing that showed
// everything must not suggest there is more to see.
func TestQueryListNoTruncationNote(t *testing.T) {
	f := &fakeServer{savedQueries: 3}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "list", "--limit", "3")
	if err != nil {
		t.Fatalf("query list error = %v", err)
	}
	assertNoNote(t, errOut)
	if _, rows := listRows(t, out); len(rows) != 3 {
		t.Errorf("output = %q, want the three rows and nothing else", out)
	}
}

// TestQueryListRejectsBadLimit covers the limits the server would refuse
// as a page_size: they are caught before anything is sent.
func TestQueryListRejectsBadLimit(t *testing.T) {
	for _, limit := range []string{"0", "-1"} {
		t.Run(limit, func(t *testing.T) {
			f := &fakeServer{savedQueries: 3}
			srv := f.start(t)

			_, err := runRdsh(t, srv, "", "query", "list", "--limit", limit)
			if err == nil || !strings.Contains(err.Error(), "--limit") {
				t.Fatalf("error = %v, want one naming --limit", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.listed != nil {
				t.Errorf("listing requests = %v, want the invocation refused before any request", f.listed)
			}
		})
	}
}

// TestQueryListTimeoutIsATimeout pins the exit code contract: a listing is
// a read, so a deadline that cuts it off leaves nothing behind and
// re-running is safe — which is what 124 tells an agent to do.
func TestQueryListTimeoutIsATimeout(t *testing.T) {
	f := &fakeServer{hangListQueries: true}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "list", "--timeout", "50ms")
	if !errors.Is(err, errTimeout) {
		t.Fatalf("error = %v, want errTimeout", err)
	}
}

// TestQueryShowPrintsTheSQL covers the default output, which is the whole
// point of the command: the stored SQL and nothing else, so that
// `rdsh query show <id> > q.sql` produces a file `rdsh run -f` can take.
// The trailing newline is normalised to exactly one either way, since a
// query stored with one and a query stored without must give the same file.
func TestQueryShowPrintsTheSQL(t *testing.T) {
	const sql = "SELECT id\nFROM users\nWHERE created_at > now() - interval '7 days'"
	tests := []struct {
		name  string
		saved string
	}{
		{name: "stored without a trailing newline", saved: sql},
		{name: "stored with one", saved: sql + "\n"},
		{name: "stored with several", saved: sql + "\n\n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQuerySQL: tt.saved}
			srv := f.start(t)

			out, errOut, err := runRdshSplit(t, srv, "query", "show", "7")
			if err != nil {
				t.Fatalf("query show error = %v", err)
			}
			if want := sql + "\n"; out != want {
				t.Errorf("output = %q, want %q and nothing else", out, want)
			}
			if errOut != "" {
				t.Errorf("stderr = %q, want nothing alongside the SQL", errOut)
			}
		})
	}
}

// TestQueryShowTarget covers the forms the argument takes end to end: the
// ID, the URL, and the URL a browser copies from the query's source view.
// The parsing itself is covered by TestResolveQueryID; what this pins is
// that show reaches the same query through all three.
func TestQueryShowTarget(t *testing.T) {
	tests := []struct {
		name   string
		target string // %s stands in for the query's URL on the fake
	}{
		{name: "id", target: "7"},
		{name: "url", target: "%s"},
		{name: "url copied from the source view", target: "%s/source"},
		{name: "url with a query string and fragment", target: "%s?p_x=1#fragment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			target := strings.Replace(tt.target, "%s", savedQueryURL(srv), 1)
			out, err := runRdsh(t, srv, "", "query", "show", target)
			if err != nil {
				t.Fatalf("query show error = %v", err)
			}
			if want := defaultSavedQuerySQL + "\n"; out != want {
				t.Errorf("output = %q, want %q", out, want)
			}
		})
	}
}

// TestQueryShowAnotherInstance covers the URL-argument rule from the other
// side: a URL on some other Redash is refused before the API key is sent
// anywhere, and it is an ordinary failure rather than a timeout.
func TestQueryShowAnotherInstance(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "show", "https://redash.other.test/queries/7")
	if err == nil {
		t.Fatal("error = nil, want a URL on another instance refused")
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want an ordinary failure", err)
	}
	assertNothingSent(t, f)
}

// TestQueryShowJSON covers the machine-readable form: one object rather
// than the array of rows the other commands print, carrying the metadata
// the SQL alone cannot. The SQL keeps the > that the encoder escapes,
// which is what the rest of the package's JSON output does too.
//
// It is also the SQL exactly as stored, trailing newline and all: the
// normalisation the default output does exists so that a redirect produces
// the same file either way, and applying it here would hand back something
// other than what Redash holds.
func TestQueryShowJSON(t *testing.T) {
	const sql = "SELECT 1 WHERE 2 > 1\n"
	f := &fakeServer{savedQuerySQL: sql}
	srv := f.start(t)

	out, err := runRdsh(t, srv, "", "query", "show", "7", "--format", "json")
	if err != nil {
		t.Fatalf("query show error = %v", err)
	}
	if strings.Contains(out, ">") {
		t.Errorf("output = %q, want the > escaped as the other JSON output escapes it", out)
	}

	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	want := map[string]any{
		"id": float64(savedQueryID), "name": "saved", "description": "what it is for",
		"data_source_id": float64(5), "is_draft": true, "url": savedQueryURL(srv), "query": sql,
		// An empty array rather than a missing key or null, so a caller
		// looking for a visualization can iterate it without a branch —
		// the same reason the row output prints [] for no rows.
		"visualizations": []any{},
		"schedule":       nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("output = %v, want %v", got, want)
	}
}

// TestQueryShowJSONSchedule pins that the schedule is printed as the server
// stores it, keys rdsh never sends included: a disabled key is the server's
// only report that its scheduler gave up on the schedule, and a caller
// deciding whether the query still refreshes on its own needs to see it.
// The bytes are compared rather than decoded values, so a reordering or a
// dropped key on the way out is caught too.
func TestQueryShowJSONSchedule(t *testing.T) {
	tests := []struct {
		name string
		f    *fakeServer
		want string
	}{
		{
			name: "stored",
			f: &fakeServer{savedQuerySchedule: jsontext.Value(
				`{"until":null,"time":"09:00","interval":86400,"day_of_week":null,"disabled":true}`)},
			want: `"schedule":{"until":null,"time":"09:00","interval":86400,"day_of_week":null,"disabled":true}}`,
		},
		{
			name: "none",
			f:    &fakeServer{},
			want: `"schedule":null}`,
		},
		{
			// Every Redash sends the key; a response without it still has
			// to print a value a caller can branch on.
			name: "absent",
			f:    &fakeServer{omitSchedule: true},
			want: `"schedule":null}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := tt.f.start(t)

			out, err := runRdsh(t, srv, "", "query", "show", "7", "--format", "json")
			if err != nil {
				t.Fatalf("query show error = %v", err)
			}
			if !strings.HasSuffix(out, tt.want+"\n") {
				t.Errorf("output = %s, want it to end with %s", out, tt.want)
			}
		})
	}
}

// TestQueryShowJSONListsVisualizations covers the one way to reach a
// visualization's ID, which `rdsh visualization update` and `delete` both
// need: Redash has no endpoint that reads a visualization by ID, so it can
// only be found through the query it hangs on. The options blob is left
// out — it is the front end's schema, not a value a caller acts on.
func TestQueryShowJSONListsVisualizations(t *testing.T) {
	f := &fakeServer{savedQueryVisualizations: []map[string]any{
		{"id": 9, "type": "CHART", "name": "daily", "description": "",
			"options": map[string]any{"globalSeriesType": "line"}},
		{"id": 10, "type": "COUNTER", "name": "total"},
	}}
	srv := f.start(t)

	out, err := runRdsh(t, srv, "", "query", "show", "7", "--format", "json")
	if err != nil {
		t.Fatalf("query show error = %v", err)
	}

	var got struct {
		Visualizations []map[string]any `json:"visualizations"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	want := []map[string]any{
		{
			"id": float64(9), "type": "CHART", "name": "daily",
			// The stored options come back as they are stored. An edit
			// through --options-file replaces the whole object, so composing
			// one means reading the current keys first — and this is the only
			// place to read them: Redash registers /api/visualizations/<id>
			// but defines no GET on it.
			"options": map[string]any{"globalSeriesType": "line"},
		},
		{"id": float64(10), "type": "COUNTER", "name": "total", "options": map[string]any{}},
	}
	if !reflect.DeepEqual(got.Visualizations, want) {
		t.Errorf("visualizations = %v, want %v", got.Visualizations, want)
	}
}

// TestQueryShowJSONVisualizationOptionsRoundTrip pins that what comes out
// can go back in unchanged. `rdsh visualization update --options-file`
// replaces the options object wholesale, so anything this printing drops or
// rewrites — a key rdsh has no name for, the text a number was written with
// — is silently lost from the chart on the next edit.
func TestQueryShowJSONVisualizationOptionsRoundTrip(t *testing.T) {
	stored := map[string]any{
		"globalSeriesType": "column",
		"columnMapping":    map[string]any{"day": "x", "count": "y"},
		"series":           map[string]any{"stacking": "stack"},
		"legend":           map[string]any{"enabled": false, "placement": "auto"},
		"textFormat":       "",
	}
	f := &fakeServer{savedQueryVisualizations: []map[string]any{
		{"id": 9, "type": "CHART", "name": "daily", "options": stored},
	}}
	srv := f.start(t)

	out, err := runRdsh(t, srv, "", "query", "show", "7", "--format", "json")
	if err != nil {
		t.Fatalf("query show error = %v", err)
	}

	var got struct {
		Visualizations []struct {
			Options map[string]any `json:"options"`
		} `json:"visualizations"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if len(got.Visualizations) != 1 {
		t.Fatalf("len(visualizations) = %d, want 1", len(got.Visualizations))
	}
	if !reflect.DeepEqual(got.Visualizations[0].Options, stored) {
		t.Errorf("options = %#v, want every stored key back as it was: %#v",
			got.Visualizations[0].Options, stored)
	}
}

// TestQueryShowRejectsRowFormats covers the one place show's --format
// differs from every other command's: a multi-line SQL body does not fit a
// row format, so json is the only value, and anything else fails while
// cobra parses the flags — before the query is even read.
func TestQueryShowRejectsRowFormats(t *testing.T) {
	for _, f := range []string{"csv", "tsv", "jso"} {
		t.Run(f, func(t *testing.T) {
			srvFake := &fakeServer{}
			srv := srvFake.start(t)

			_, err := runRdsh(t, srv, "", "query", "show", "7", "--format", f)
			if err == nil {
				t.Fatalf("error = nil, want --format %s refused", f)
			}
			if !strings.Contains(err.Error(), "json") {
				t.Errorf("error = %v, want it to name json as the only value", err)
			}
			assertNothingSent(t, srvFake)
		})
	}
}

// TestQueryShowMissingQuery covers a query that is not there: the API's own
// failure surfaces, and it is an ordinary failure rather than a timeout, so
// re-running with a longer --timeout is not suggested.
func TestQueryShowMissingQuery(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "show", "999")
	if err == nil {
		t.Fatal("error = nil, want the API failure reported")
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want an ordinary failure", err)
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error = %v, want it to carry the server's status", err)
	}
}

// TestQueryShowTimeoutIsATimeout pins the exit code contract: a show is a
// read, so a deadline that cuts it off leaves the query as it was and
// re-running is safe — which is what 124 tells an agent to do.
func TestQueryShowTimeoutIsATimeout(t *testing.T) {
	f := &fakeServer{hangGet: true}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "show", "7", "--timeout", "50ms")
	if !errors.Is(err, errTimeout) {
		t.Fatalf("error = %v, want errTimeout", err)
	}
}

// storedParameters is the parameter set most of the refresh tests execute
// against: one with a number default, one with a text default, and one
// defined without a default at all.
func storedParameters() []map[string]any {
	return []map[string]any{
		{"name": "days", "type": "number", "value": 7},
		{"name": "team", "type": "text", "value": "core"},
	}
}

// assertRefreshedWith checks the parameter values the execution carried.
func assertRefreshedWith(t *testing.T, f *fakeServer, want map[string]any) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refreshed == nil {
		t.Fatal("the query was never executed")
	}
	if got := f.refreshed["parameters"]; !reflect.DeepEqual(got, want) {
		t.Errorf("executed parameters = %#v, want %#v", got, want)
	}
}

// TestQueryRefreshPrintsResult covers the plain case: a query with nothing
// to substitute executes and prints the same rows `rdsh run` would, with
// stderr left empty because the values it ran with are the query's own.
func TestQueryRefreshPrintsResult(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "refresh", "7")
	if err != nil {
		t.Fatalf("query refresh error = %v", err)
	}
	if out != wantCSV {
		t.Errorf("output = %q, want %q", out, wantCSV)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want nothing when the query runs with its own defaults", errOut)
	}
	assertRefreshedWith(t, f, map[string]any{})
}

// TestQueryRefreshSendsStoredDefaults pins the client-side merge Redash
// makes necessary: the server fills nothing in, so every stored default has
// to travel with the execution or the placeholder counts as missing. The
// number arrives as a number — a stringified one would render a different
// text and leave the query page's result where it was.
func TestQueryRefreshSendsStoredDefaults(t *testing.T) {
	f := &fakeServer{savedQueryParameters: storedParameters()}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "refresh", "7")
	if err != nil {
		t.Fatalf("query refresh error = %v", err)
	}
	if out != wantCSV {
		t.Errorf("output = %q, want %q", out, wantCSV)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want nothing when the query runs with its own defaults", errOut)
	}
	assertRefreshedWith(t, f, map[string]any{"days": float64(7), "team": "core"})
}

// TestQueryRefreshParamOverrides covers --param: it replaces the stored
// default for the execution, and everything after the first = is the value.
func TestQueryRefreshParamOverrides(t *testing.T) {
	f := &fakeServer{savedQueryParameters: storedParameters()}
	srv := f.start(t)

	if _, _, err := runRdshSplit(t, srv, "query", "refresh", "7",
		"--param", "days=30", "--param", "team=data=platform"); err != nil {
		t.Fatalf("query refresh error = %v", err)
	}
	assertRefreshedWith(t, f, map[string]any{"days": "30", "team": "data=platform"})
}

// TestQueryRefreshParamForAnUndefinedParameter covers the queries `rdsh
// query create` saves: they carry no parameter definitions at all, so a
// --param the query knows nothing about is the only way their placeholders
// are ever filled and has to travel as it is.
func TestQueryRefreshParamForAnUndefinedParameter(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	if _, _, err := runRdshSplit(t, srv, "query", "refresh", "7", "--param", "since=2026-01-01"); err != nil {
		t.Fatalf("query refresh error = %v", err)
	}
	assertRefreshedWith(t, f, map[string]any{"since": "2026-01-01"})
}

// TestQueryRefreshNoticeOnOverride pins the caveat the command exists to
// make visible: an execution whose values are not the query's own still
// returns data, but the result everyone else sees does not move. The notice
// goes to stderr and the run still succeeds, so stdout stays parseable as
// the result alone.
func TestQueryRefreshNoticeOnOverride(t *testing.T) {
	tests := []struct {
		name       string
		parameters []map[string]any
		param      string
	}{
		{name: "value differs from the stored default", parameters: storedParameters(), param: "days=30"},
		{
			name:       "parameter defined without a stored default",
			parameters: []map[string]any{{"name": "since", "type": "date", "value": nil}},
			param:      "since=2026-01-01",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQueryParameters: tt.parameters}
			srv := f.start(t)

			out, errOut, err := runRdshSplit(t, srv, "query", "refresh", "7", "--param", tt.param)
			if err != nil {
				t.Fatalf("query refresh error = %v", err)
			}
			if out != wantCSV {
				t.Errorf("output = %q, want the result alone on stdout", out)
			}
			if !strings.Contains(errOut, "stored defaults") {
				t.Errorf("stderr = %q, want a notice that the query page keeps its previous result", errOut)
			}
			if lines := strings.Count(errOut, "\n"); lines != 1 {
				t.Errorf("stderr = %q, want a single line", errOut)
			}
		})
	}
}

// TestQueryRefreshNoticeUnderJSON pins that the notice is not tied to the
// row formats: it is on stderr, so the stdout contract is untouched
// whichever --format the caller picked.
func TestQueryRefreshNoticeUnderJSON(t *testing.T) {
	f := &fakeServer{savedQueryParameters: storedParameters()}
	srv := f.start(t)

	out, errOut, err := runRdshSplit(t, srv, "query", "refresh", "7", "--param", "days=30", "--format", "json")
	if err != nil {
		t.Fatalf("query refresh error = %v", err)
	}
	if !strings.HasPrefix(out, "[") {
		t.Errorf("output = %q, want the JSON result alone on stdout", out)
	}
	if !strings.Contains(errOut, "stored defaults") {
		t.Errorf("stderr = %q, want the notice under --format json too", errOut)
	}
}

// TestQueryRefreshParamMatchingTheDefault covers the boundary the notice
// turns on: a --param that spells out the stored default is not an override
// at all, so the execution stays the one the query page makes and no notice
// is printed. The stored value travels rather than the string it was
// matched against, so a number stays a number.
func TestQueryRefreshParamMatchingTheDefault(t *testing.T) {
	f := &fakeServer{savedQueryParameters: storedParameters()}
	srv := f.start(t)

	_, errOut, err := runRdshSplit(t, srv, "query", "refresh", "7", "--param", "days=7")
	if err != nil {
		t.Fatalf("query refresh error = %v", err)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want no notice for a value equal to the stored default", errOut)
	}
	assertRefreshedWith(t, f, map[string]any{"days": float64(7), "team": "core"})
}

// TestQueryRefreshMissingParameter covers a placeholder nothing covers: the
// server refuses the execution, and its message is what says which one. It
// is an ordinary failure rather than a timeout — re-running unchanged would
// fail the same way.
func TestQueryRefreshMissingParameter(t *testing.T) {
	f := &fakeServer{
		missingParameter:     true,
		savedQueryParameters: []map[string]any{{"name": "since", "type": "date", "value": nil}},
	}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "refresh", "7")
	if err == nil {
		t.Fatal("error = nil, want the execution refused")
	}
	if errors.Is(err, errTimeout) {
		t.Errorf("error = %v, want an ordinary failure", err)
	}
	if !strings.Contains(err.Error(), "Missing parameter value for: since") {
		t.Errorf("error = %v, want the server's missing-parameter message", err)
	}
	// The parameter carries no stored default, so nothing was invented for
	// it: leaving it out is what makes the server name it.
	assertRefreshedWith(t, f, map[string]any{})
}

// TestQueryRefreshRejectsMalformedParam pins that a --param with no name to
// bind to is caught before anything is sent, rather than reaching the
// server as a parameter set that is missing one.
func TestQueryRefreshRejectsMalformedParam(t *testing.T) {
	tests := []struct {
		name  string
		param string
	}{
		{name: "no separator", param: "days"},
		{name: "empty name", param: "=30"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			_, err := runRdsh(t, srv, "", "query", "refresh", "7", "--param", tt.param)
			if err == nil {
				t.Fatal("error = nil, want the malformed --param refused")
			}
			if !strings.Contains(err.Error(), tt.param) {
				t.Errorf("error = %v, want it to quote the value it refused", err)
			}
			assertNothingSent(t, f)
		})
	}
}

// TestQueryRefreshTarget covers the forms the argument takes end to end,
// the way TestQueryShowTarget does for show.
func TestQueryRefreshTarget(t *testing.T) {
	tests := []struct {
		name   string
		target string // %s stands in for the query's URL on the fake
	}{
		{name: "id", target: "7"},
		{name: "url", target: "%s"},
		{name: "url copied from the source view", target: "%s/source"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			target := strings.Replace(tt.target, "%s", savedQueryURL(srv), 1)
			out, err := runRdsh(t, srv, "", "query", "refresh", target)
			if err != nil {
				t.Fatalf("query refresh error = %v", err)
			}
			if out != wantCSV {
				t.Errorf("output = %q, want %q", out, wantCSV)
			}
		})
	}
}

// TestQueryRefreshTimeoutCancelsJob pins the exit code contract and what it
// promises: the deadline stops the wait, the server-side job is cancelled
// rather than left running, and 124 says re-running is safe.
func TestQueryRefreshTimeoutCancelsJob(t *testing.T) {
	f := &fakeServer{neverDone: true}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "refresh", "7", "--timeout", "50ms")
	if !errors.Is(err, errTimeout) {
		t.Fatalf("error = %v, want errTimeout", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.cancelled {
		t.Error("job was not cancelled on the server")
	}
}

// TestQueryRefreshReadTimeoutIsATimeout covers the other server call the
// command makes: the read that supplies the stored defaults. It leaves the
// query as it was, so a deadline there is a timeout too.
func TestQueryRefreshReadTimeoutIsATimeout(t *testing.T) {
	f := &fakeServer{hangGet: true}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "refresh", "7", "--timeout", "50ms")
	if !errors.Is(err, errTimeout) {
		t.Fatalf("error = %v, want errTimeout", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refreshed != nil {
		t.Errorf("executed body = %v, want no execution after the read timed out", f.refreshed)
	}
}

// assertNotUpdated is assertNothingSent for the checks an update can only
// make after reading the query: the read is expected, the write is not.
func assertNotUpdated(t *testing.T, f *fakeServer) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updated != nil {
		t.Errorf("update body = %v, want no update at all", f.updated)
	}
}

// TestQueryCreateParameterDefinitions is what the whole feature is for: a
// parametrized query saved with defaults gets a query hash Redash can match
// an existing result to, so the URL opens with data on it for everyone
// rather than only for whoever runs it next.
func TestQueryCreateParameterDefinitions(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "create", "--name", "signups",
		"SELECT * FROM users WHERE id = {{user_id}} AND team = {{team}}",
		"--data-source", "5",
		"--param-default", "user_id=42", "--param-type", "user_id=number",
		"--param-default", "team=core"); err != nil {
		t.Fatalf("query create error = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]any{"parameters": []any{
		map[string]any{"name": "user_id", "title": "user_id", "type": "number", "value": float64(42)},
		map[string]any{"name": "team", "title": "team", "type": "text", "value": "core"},
	}}
	if !reflect.DeepEqual(f.created["options"], want) {
		t.Errorf("created options = %v, want %v", f.created["options"], want)
	}
}

// TestQueryCreateEmptyDefault pins that an empty text default is a value
// rather than an omission. Stored as no default at all, the parameter would
// keep the query's shared result from ever linking — the failure defining
// one exists to avoid.
func TestQueryCreateEmptyDefault(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "create", "--name", "q",
		"SELECT {{note}}", "--data-source", "5", "--param-default", "note="); err != nil {
		t.Fatalf("query create error = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]any{"parameters": []any{
		map[string]any{"name": "note", "title": "note", "type": "text", "value": ""},
	}}
	if !reflect.DeepEqual(f.created["options"], want) {
		t.Errorf("created options = %v, want %v", f.created["options"], want)
	}
}

// TestQueryCreateRejectsBadParameters covers the checks that run before
// anything reaches the server. A create that got through with a broken
// definition would leave a query behind that has to be found and fixed.
func TestQueryCreateRejectsBadParameters(t *testing.T) {
	tests := []struct {
		name    string
		sql     string
		args    []string
		wantErr string
	}{
		{
			name:    "placeholder with no default",
			sql:     "SELECT {{user_id}}, {{team}}",
			args:    []string{"--param-default", "user_id=42"},
			wantErr: "team",
		},
		{
			name:    "default for a name the SQL never uses",
			sql:     "SELECT {{user_id}}",
			args:    []string{"--param-default", "user_id=42", "--param-default", "usr_id=1"},
			wantErr: "usr_id",
		},
		{
			name:    "default that is not of its type",
			sql:     "SELECT {{user_id}}",
			args:    []string{"--param-default", "user_id=abc", "--param-type", "user_id=number"},
			wantErr: "user_id",
		},
		{
			name:    "dotted placeholder",
			sql:     "SELECT {{d.start}}",
			args:    nil,
			wantErr: "d.start",
		},
		{
			name:    "section placeholder",
			sql:     "SELECT 1 {{#cond}}AND 2{{/cond}}",
			args:    nil,
			wantErr: "cond",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			args := append([]string{"query", "create", "--name", "q", tt.sql, "--data-source", "5"}, tt.args...)
			_, err := runRdsh(t, srv, "", args...)
			if err == nil {
				t.Fatal("error = nil, want the invocation refused")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.created != nil {
				t.Errorf("created query = %v, want nothing sent", f.created)
			}
		})
	}
}

// TestQueryCreateIgnoresNonParameterTags keeps the coverage check to what
// Redash counts as a parameter: a query full of tags it never collects has
// nothing to define, and demanding a definition would make it unsavable.
func TestQueryCreateIgnoresNonParameterTags(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	sql := "SELECT {{{raw}}}, {{&also}} {{!note}} {{>part}} {{^unless}}1{{/unless}}"
	if _, err := runRdsh(t, srv, "", "query", "create", "--name", "q", sql, "--data-source", "5"); err != nil {
		t.Fatalf("query create error = %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.created["options"]; ok {
		t.Errorf("created options = %v, want no options key", f.created["options"])
	}
}

// TestQueryUpdateParameterDefinitionsMerge is the read-modify-write an
// update depends on: Redash replaces options wholesale, so a change to one
// default has to leave every other key of the object exactly as it was.
func TestQueryUpdateParameterDefinitionsMerge(t *testing.T) {
	f := &fakeServer{savedQuerySQL: "SELECT {{since}}, {{team}}", savedQueryOptions: map[string]any{
		"apply_auto_limit": true,
		"parameters": []map[string]any{
			{"name": "since", "title": "Target date", "type": "date", "value": "2026-01-01"},
			{"name": "team", "title": "Team", "type": "text", "value": "core"},
		},
	}}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7",
		"--param-default", "since=2026-08-01"); err != nil {
		t.Fatalf("query update error = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]any{
		"apply_auto_limit": true,
		"parameters": []any{
			map[string]any{"name": "since", "title": "Target date", "type": "date", "value": "2026-08-01"},
			map[string]any{"name": "team", "title": "Team", "type": "text", "value": "core"},
		},
	}
	if !reflect.DeepEqual(f.updated["options"], want) {
		t.Errorf("update options = %v, want %v", f.updated["options"], want)
	}
}

// TestQueryUpdateRegexPromotesType covers the flag that carries an
// implication: a pattern only applies to a text-pattern parameter, so
// setting one sets the type with it.
func TestQueryUpdateRegexPromotesType(t *testing.T) {
	f := &fakeServer{savedQuerySQL: "SELECT {{status}}", savedQueryParameters: []map[string]any{
		{"name": "status", "title": "Status", "type": "text", "value": "AB12"},
	}}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7",
		"--param-regex", `status=[A-Z]{2}[0-9]{2}`); err != nil {
		t.Fatalf("query update error = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]any{"parameters": []any{map[string]any{
		"name": "status", "title": "Status", "type": "text-pattern",
		"value": "AB12", "regex": `[A-Z]{2}[0-9]{2}`,
	}}}
	if !reflect.DeepEqual(f.updated["options"], want) {
		t.Errorf("update options = %v, want %v", f.updated["options"], want)
	}
}

// TestQueryUpdateTypeOnlyUsesTheStoredRegex is the same rule read the other
// way: an entry that already holds a pattern needs no --param-regex to be
// named a text-pattern parameter.
func TestQueryUpdateTypeOnlyUsesTheStoredRegex(t *testing.T) {
	f := &fakeServer{savedQuerySQL: "SELECT {{status}}", savedQueryParameters: []map[string]any{
		{"name": "status", "type": "text", "value": "AB12", "regex": `[A-Z]{2}[0-9]{2}`},
	}}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7",
		"--param-type", "status=text-pattern"); err != nil {
		t.Fatalf("query update error = %v", err)
	}
}

// TestQueryUpdateRejectsBadParameters covers the refusals an update makes
// once it has read the query. None of them may write: a definition saved in
// a state Redash refuses at execution time is one whose only symptom is a
// shared result that stops moving.
func TestQueryUpdateRejectsBadParameters(t *testing.T) {
	tests := []struct {
		name       string
		sql        string
		parameters []map[string]any
		args       []string
		wantErr    string
	}{
		{
			name:       "stored default is not of the new type",
			sql:        "SELECT {{n}}",
			parameters: []map[string]any{{"name": "n", "type": "text", "value": "abc"}},
			args:       []string{"--param-type", "n=number"},
			wantErr:    "n",
		},
		{
			name:       "definition rdsh cannot express",
			sql:        "SELECT {{status}}",
			parameters: []map[string]any{{"name": "status", "type": "enum", "value": "core"}},
			args:       []string{"--param-default", "status=active"},
			wantErr:    "enum",
		},
		{
			name:       "new SQL asks for a parameter nothing defines",
			sql:        "SELECT {{n}}",
			parameters: []map[string]any{{"name": "n", "type": "text", "value": "a"}},
			args:       []string{"SELECT {{n}}, {{m}}"},
			wantErr:    "m",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQuerySQL: tt.sql, savedQueryParameters: tt.parameters}
			srv := f.start(t)

			_, err := runRdsh(t, srv, "", append([]string{"query", "update", "7"}, tt.args...)...)
			if err == nil {
				t.Fatal("error = nil, want the update refused")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			assertNotUpdated(t, f)
		})
	}
}

// TestQueryUpdateMalformedParamIsRefusedBeforeTheRead pins that a flag which
// cannot be read at all costs no request: nothing about it needs the query.
func TestQueryUpdateMalformedParamIsRefusedBeforeTheRead(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7", "--param-default", "days"); err == nil {
		t.Fatal("error = nil, want a --param-default with no name refused")
	}
	assertNothingSent(t, f)
}

// TestQueryUpdateMetadataSkipsCoverage keeps the coverage check off the
// edits it has no business blocking: a query whose parameters have no
// defaults is exactly the query this feature exists to fix, and renaming it
// must not be the thing that demands they be defined first.
func TestQueryUpdateMetadataSkipsCoverage(t *testing.T) {
	f := &fakeServer{savedQuerySQL: "SELECT {{since}}, {{range.start}}"}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7", "--name", "renamed"); err != nil {
		t.Fatalf("query update error = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.updated["options"]; ok {
		t.Errorf("update options = %v, want no options key", f.updated["options"])
	}
}

// TestQueryUpdateWithoutChangesNamesTheParameterFlags keeps the refusal's
// advice complete now that there are more ways to change a query.
func TestQueryUpdateWithoutChangesNamesTheParameterFlags(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "update", "7")
	if err == nil {
		t.Fatal("error = nil, want an update with nothing to change refused")
	}
	for _, flag := range []string{"--param-default", "--schedule-interval", "--schedule-time",
		"--schedule-day", "--schedule-until", "--no-schedule"} {
		if !strings.Contains(err.Error(), flag) {
			t.Errorf("error = %v, want it to list %s among the ways to change a query", err, flag)
		}
	}
}

// Dates the schedule tests hold an end date against. Far enough from today
// that the side of it they fall on never depends on when the suite runs;
// todayUTC is the boundary itself, which has to be refused.
const (
	pastDate   = "2020-01-01"
	futureDate = "2099-01-01"
)

func todayUTC() string { return time.Now().UTC().Format(scheduleDateLayout) }

// sentSchedule returns the schedule key of a request body, and whether the
// body carried the key at all — an explicit null is a removal, an absent key
// leaves the schedule alone.
func sentSchedule(t *testing.T, f *fakeServer, body func(*fakeServer) map[string]any) (any, bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	schedule, ok := body(f)["schedule"]
	return schedule, ok
}

func createdBody(f *fakeServer) map[string]any { return f.created }
func updatedBody(f *fakeServer) map[string]any { return f.updated }

// TestQueryCreateSchedule covers what a schedule set on create sends: the
// schedule travels on the create itself, with all four keys the scheduler
// reads by subscript and nothing else — a missing key, or a disabled one,
// makes the server disable the schedule without a word.
func TestQueryCreateSchedule(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want map[string]any
	}{
		{
			name: "daily",
			args: []string{"--schedule-interval", "1d", "--schedule-time", "09:00"},
			want: map[string]any{"interval": float64(86400), "time": "09:00", "day_of_week": nil, "until": nil},
		},
		{
			name: "weekly, day written in any case",
			args: []string{"--schedule-interval", "1w", "--schedule-time", "09:00", "--schedule-day", "MONday"},
			want: map[string]any{"interval": float64(604800), "time": "09:00", "day_of_week": "Monday", "until": nil},
		},
		{
			name: "hourly until a date",
			args: []string{"--schedule-interval", "1h", "--schedule-until", futureDate},
			want: map[string]any{"interval": float64(3600), "time": nil, "day_of_week": nil, "until": futureDate},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			args := append([]string{"query", "create", "--name", "q", "SELECT 1", "--data-source", "5"}, tt.args...)
			if _, err := runRdsh(t, srv, "", args...); err != nil {
				t.Fatalf("query create error = %v", err)
			}
			got, _ := sentSchedule(t, f, createdBody)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("created schedule = %v, want %v", got, tt.want)
			}
			// Publishing is a second request; the schedule must not ride on
			// it as a follow-up update.
			if schedule, ok := sentSchedule(t, f, updatedBody); ok {
				t.Errorf("publish carried schedule %v, want it only on the create", schedule)
			}
		})
	}
}

// TestQueryCreateWithoutScheduleAsksNothing keeps a create that sets no
// schedule from saying anything about one: no schedule key, and no request
// for the instance's intervals it has no use for.
func TestQueryCreateWithoutScheduleAsksNothing(t *testing.T) {
	f := &fakeServer{}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "create", "--name", "q", "SELECT 1", "--data-source", "5"); err != nil {
		t.Fatalf("query create error = %v", err)
	}
	if schedule, ok := sentSchedule(t, f, createdBody); ok {
		t.Errorf("created schedule = %v, want no schedule key", schedule)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configReads != 0 {
		t.Errorf("GET /api/config arrived %d times, want none", f.configReads)
	}
}

// TestQueryCreateRejectsBadSchedules covers every refusal a schedule flag
// can earn on create. Each has to come before the create, or the bad flag
// leaves a query behind.
func TestQueryCreateRejectsBadSchedules(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"interval the instance does not offer", []string{"--schedule-interval", "45m"},
			"1m, 5m, 10m, 15m, 30m, 1h, 2h, 3h, 4h, 5h, 6h, 7h, 8h, 9h, 10h, 11h, 12h, 1d, 1w, 2w, 30d"},
		{"time with an interval under a day", []string{"--schedule-interval", "1h", "--schedule-time", "09:00"},
			"whole number of days"},
		{"time with an interval of a fractional day count", []string{"--schedule-interval", "36h", "--schedule-time", "09:00"},
			"whole number of days"},
		{"day with an interval that is not whole weeks",
			[]string{"--schedule-interval", "1d", "--schedule-time", "09:00", "--schedule-day", "monday"},
			"whole number of weeks"},
		{"day without a time", []string{"--schedule-interval", "1w", "--schedule-day", "monday"},
			"--schedule-time"},
		{"time without a leading zero", []string{"--schedule-interval", "1d", "--schedule-time", "9:00"}, "9:00"},
		{"time out of range", []string{"--schedule-interval", "1d", "--schedule-time", "24:00"}, "24:00"},
		{"day that is not one", []string{"--schedule-interval", "1w", "--schedule-time", "09:00",
			"--schedule-day", "funday"}, "funday"},
		{"malformed date", []string{"--schedule-interval", "1d", "--schedule-until", "2099-13-01"}, "2099-13-01"},
		{"past date", []string{"--schedule-interval", "1d", "--schedule-until", pastDate}, pastDate},
		{"today", []string{"--schedule-interval", "1d", "--schedule-until", todayUTC()}, todayUTC()},
		{"empty date", []string{"--schedule-interval", "1d", "--schedule-until", ""}, "--schedule-until"},
		{"time without an interval", []string{"--schedule-time", "09:00"}, "--schedule-interval"},
		{"day without an interval", []string{"--schedule-day", "monday"}, "--schedule-interval"},
		{"date without an interval", []string{"--schedule-until", futureDate}, "--schedule-interval"},
		{"interval that is no duration", []string{"--schedule-interval", "daily"}, "daily"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			args := append([]string{"query", "create", "--name", "q", "SELECT 1", "--data-source", "5"}, tt.args...)
			_, err := runRdsh(t, srv, "", args...)
			if err == nil {
				t.Fatal("error = nil, want the invocation refused")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.created != nil {
				t.Errorf("created query = %v, want nothing sent", f.created)
			}
		})
	}
}

// dailySchedule is a stored schedule in the shape rdsh writes, for the
// update tests to change.
func dailySchedule(until any) map[string]any {
	return map[string]any{"interval": 86400, "time": "09:00", "day_of_week": nil, "until": until}
}

// TestQueryUpdateSchedule covers how an update composes the schedule it
// sends from the one the query has: the interval, time and day are replaced
// as a unit, and the end date is kept unless the invocation says otherwise.
func TestQueryUpdateSchedule(t *testing.T) {
	tests := []struct {
		name       string
		stored     any
		args       []string
		want       map[string]any
		wantConfig int
	}{
		{
			name:   "new interval drops the time and keeps the end date",
			stored: dailySchedule(futureDate),
			args:   []string{"--schedule-interval", "1h"},
			want: map[string]any{"interval": float64(3600), "time": nil, "day_of_week": nil,
				"until": futureDate},
			wantConfig: 1,
		},
		{
			name:   "end date alone",
			stored: dailySchedule(nil),
			args:   []string{"--schedule-until", futureDate},
			want: map[string]any{"interval": float64(86400), "time": "09:00", "day_of_week": nil,
				"until": futureDate},
		},
		{
			name:   "end date cleared",
			stored: dailySchedule(futureDate),
			args:   []string{"--schedule-until", ""},
			want: map[string]any{"interval": float64(86400), "time": "09:00", "day_of_week": nil,
				"until": nil},
		},
		{
			name:   "expired end date dropped alongside a new interval",
			stored: dailySchedule(pastDate),
			args:   []string{"--schedule-interval", "1w", "--schedule-until", ""},
			want: map[string]any{"interval": float64(604800), "time": nil, "day_of_week": nil,
				"until": nil},
			wantConfig: 1,
		},
		{
			name:   "first schedule",
			stored: nil,
			args:   []string{"--schedule-interval", "1d", "--schedule-time", "23:30"},
			want: map[string]any{"interval": float64(86400), "time": "23:30", "day_of_week": nil,
				"until": nil},
			wantConfig: 1,
		},
		{
			// Replacing the trio is the way to repair a schedule stored in
			// a shape rdsh cannot read: the end date it cannot read is
			// dropped rather than refused.
			name:   "unreadable schedule replaced",
			stored: map[string]any{},
			args:   []string{"--schedule-interval", "1d"},
			want: map[string]any{"interval": float64(86400), "time": nil, "day_of_week": nil,
				"until": nil},
			wantConfig: 1,
		},
		{
			name:   "interval stored as a string replaced",
			stored: map[string]any{"interval": "86400"},
			args:   []string{"--schedule-interval", "1d"},
			want: map[string]any{"interval": float64(86400), "time": nil, "day_of_week": nil,
				"until": nil},
			wantConfig: 1,
		},
		{
			name:   "disabled schedule set again",
			stored: map[string]any{"interval": 86400, "time": "9", "day_of_week": nil, "until": nil, "disabled": true},
			args:   []string{"--schedule-interval", "1d", "--schedule-time", "09:00"},
			want: map[string]any{"interval": float64(86400), "time": "09:00", "day_of_week": nil,
				"until": nil},
			wantConfig: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQuerySchedule: tt.stored}
			srv := f.start(t)

			if _, err := runRdsh(t, srv, "", append([]string{"query", "update", "7"}, tt.args...)...); err != nil {
				t.Fatalf("query update error = %v", err)
			}
			got, _ := sentSchedule(t, f, updatedBody)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("updated schedule = %v, want %v", got, tt.want)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.configReads != tt.wantConfig {
				t.Errorf("GET /api/config arrived %d times, want %d", f.configReads, tt.wantConfig)
			}
		})
	}
}

// TestQueryUpdateRejectsBadSchedules covers the refusals an update earns,
// each before anything is written. The ones that depend on the stored
// schedule necessarily read the query first.
func TestQueryUpdateRejectsBadSchedules(t *testing.T) {
	tests := []struct {
		name    string
		stored  any
		args    []string
		wantErr string
	}{
		{"time without an interval", dailySchedule(nil), []string{"--schedule-time", "10:00"},
			"--schedule-interval"},
		{"day without an interval", dailySchedule(nil), []string{"--schedule-day", "monday"},
			"--schedule-interval"},
		{"end date on a query with no schedule", nil, []string{"--schedule-until", futureDate},
			"no schedule"},
		{"end date on a schedule of nulls", map[string]any{"interval": nil, "time": nil,
			"day_of_week": nil, "until": nil}, []string{"--schedule-until", futureDate}, "no schedule"},
		{"end date on a disabled schedule",
			map[string]any{"interval": 86400, "time": "09:00", "day_of_week": nil, "until": nil, "disabled": true},
			[]string{"--schedule-until", futureDate}, "--schedule-interval"},
		{"end date on an empty object", map[string]any{}, []string{"--schedule-until", futureDate},
			"--schedule-interval"},
		{"end date on an interval stored as a string",
			map[string]any{"interval": "86400", "time": nil, "day_of_week": nil, "until": nil},
			[]string{"--schedule-until", futureDate}, "--schedule-interval"},
		{"end date that is not after today", dailySchedule(nil), []string{"--schedule-until", todayUTC()},
			todayUTC()},
		{"expired end date kept by a new interval", dailySchedule(pastDate),
			[]string{"--schedule-interval", "1h"}, `--schedule-until ""`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQuerySchedule: tt.stored}
			srv := f.start(t)

			_, err := runRdsh(t, srv, "", append([]string{"query", "update", "7"}, tt.args...)...)
			if err == nil {
				t.Fatal("error = nil, want the invocation refused")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			assertNotUpdated(t, f)
		})
	}
}

// TestQueryUpdateHonoursANarrowedIntervalList pins that the allowed
// intervals are the instance's own rather than Redash's defaults: an
// administrator who narrowed them to spare the warehouse is what the check
// exists for, and the refusal lists only what this instance offers.
func TestQueryUpdateHonoursANarrowedIntervalList(t *testing.T) {
	f := &fakeServer{refreshIntervals: []int{3600, 86400}, savedQuerySchedule: dailySchedule(nil)}
	srv := f.start(t)

	_, err := runRdsh(t, srv, "", "query", "update", "7", "--schedule-interval", "1w")
	if err == nil {
		t.Fatal("error = nil, want an interval the instance does not offer refused")
	}
	if !strings.HasSuffix(err.Error(), "pass one of 1h, 1d") {
		t.Errorf("error = %v, want it to list exactly the instance's intervals, 1h and 1d", err)
	}
	assertNotUpdated(t, f)
}

// TestQueryUpdateNoSchedule covers removing a schedule: an explicit null,
// which is the only body that does it. No parameter is checked on the way,
// since a query that runs no more needs no defaults to run with.
func TestQueryUpdateNoSchedule(t *testing.T) {
	f := &fakeServer{
		savedQuerySchedule:   dailySchedule(nil),
		savedQuerySQL:        "SELECT {{since}}",
		savedQueryParameters: []map[string]any{{"name": "since", "title": "since", "type": "text"}},
	}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7", "--no-schedule"); err != nil {
		t.Fatalf("query update error = %v", err)
	}
	schedule, ok := sentSchedule(t, f, updatedBody)
	if !ok || schedule != nil {
		t.Errorf("updated schedule = %v (present: %v), want an explicit null", schedule, ok)
	}
}

// TestQueryUpdateNoScheduleExcludesTheOthers keeps --no-schedule from being
// combined with a flag that sets one: which of the two would win is not
// something a caller should have to guess.
func TestQueryUpdateNoScheduleExcludesTheOthers(t *testing.T) {
	for _, args := range [][]string{
		{"--schedule-interval", "1d"},
		{"--schedule-time", "09:00"},
		{"--schedule-day", "monday"},
		{"--schedule-until", futureDate},
	} {
		t.Run(args[0], func(t *testing.T) {
			f := &fakeServer{}
			srv := f.start(t)

			_, err := runRdsh(t, srv, "", append([]string{"query", "update", "7", "--no-schedule"}, args...)...)
			if err == nil {
				t.Fatal("error = nil, want the combination refused")
			}
			// cobra's own wording for a mutually exclusive group, which says
			// the refusal came from flag parsing rather than from a later
			// check that happens to fail on the same arguments.
			if !strings.Contains(err.Error(), "none of the others can be") {
				t.Errorf("error = %v, want the flags refused as mutually exclusive", err)
			}
			assertNothingSent(t, f)
		})
	}
}

// TestQueryUpdateScheduleChecksParameters covers the check a schedule adds:
// a scheduled run fills parameters only from their stored defaults, so a
// placeholder without one makes every run fail. It applies to definitions
// the Redash UI wrote too, which no flag in the invocation touches.
func TestQueryUpdateScheduleChecksParameters(t *testing.T) {
	tests := []struct {
		name    string
		sql     string
		params  []map[string]any
		args    []string
		wantErr string
	}{
		{
			name:    "definition without a default",
			sql:     "SELECT {{since}}",
			params:  []map[string]any{{"name": "since", "title": "since", "type": "text"}},
			args:    []string{"--schedule-interval", "1d"},
			wantErr: "{{since}}",
		},
		{
			name:    "definition with a null default",
			sql:     "SELECT {{since}}",
			params:  []map[string]any{{"name": "since", "title": "since", "type": "text", "value": nil}},
			args:    []string{"--schedule-interval", "1d"},
			wantErr: "{{since}}",
		},
		{
			name:    "placeholder with no definition",
			sql:     "SELECT {{since}}",
			args:    []string{"--schedule-interval", "1d"},
			wantErr: "{{since}}",
		},
		{
			name:    "range defined in the UI without a default",
			sql:     "SELECT 1 WHERE d BETWEEN '{{p.start}}' AND '{{p.end}}'",
			params:  []map[string]any{{"name": "p", "title": "p", "type": "date-range"}},
			args:    []string{"--schedule-interval", "1d"},
			wantErr: "{{p.start}}",
		},
		{
			name:    "end date alone",
			sql:     "SELECT {{since}}",
			params:  []map[string]any{{"name": "since", "title": "since", "type": "text"}},
			args:    []string{"--schedule-until", futureDate},
			wantErr: "{{since}}",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeServer{savedQuerySQL: tt.sql, savedQueryParameters: tt.params,
				savedQuerySchedule: dailySchedule(nil)}
			srv := f.start(t)

			_, err := runRdsh(t, srv, "", append([]string{"query", "update", "7"}, tt.args...)...)
			if err == nil {
				t.Fatal("error = nil, want the schedule refused")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			assertNotUpdated(t, f)
		})
	}
}

// TestQueryUpdateScheduleAcceptsAUIRange covers the parameter kind the
// coverage check for new SQL refuses but a scheduled run can fill: a range
// defined in the Redash UI with a default, whose placeholders name the
// definition before the dot.
func TestQueryUpdateScheduleAcceptsAUIRange(t *testing.T) {
	f := &fakeServer{
		savedQuerySQL: "SELECT 1 WHERE d BETWEEN '{{p.start}}' AND '{{p.end}}'",
		savedQueryParameters: []map[string]any{{"name": "p", "title": "p", "type": "date-range",
			"value": map[string]any{"start": "2026-01-01", "end": "2026-02-01"}}},
	}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7", "--schedule-interval", "1d"); err != nil {
		t.Fatalf("query update error = %v", err)
	}
	if _, ok := sentSchedule(t, f, updatedBody); !ok {
		t.Error("update carried no schedule, want one")
	}
}

// TestQueryUpdateScheduleChecksTheQueryItWillBe holds the parameter check to
// the query as the update leaves it rather than as it was read: a default
// given in the same invocation is the recovery the refusal points to, and
// new SQL that starts using a parameter without one is a run that would
// fail.
func TestQueryUpdateScheduleChecksTheQueryItWillBe(t *testing.T) {
	noDefault := []map[string]any{{"name": "since", "title": "since", "type": "text"}}

	t.Run("default given alongside", func(t *testing.T) {
		f := &fakeServer{savedQuerySQL: "SELECT {{since}}", savedQueryParameters: noDefault}
		srv := f.start(t)

		if _, err := runRdsh(t, srv, "", "query", "update", "7",
			"--schedule-interval", "1d", "--param-default", "since=2026-01-01"); err != nil {
			t.Fatalf("query update error = %v", err)
		}
		if _, ok := sentSchedule(t, f, updatedBody); !ok {
			t.Error("update carried no schedule, want one")
		}
	})

	t.Run("new SQL using a parameter without a default", func(t *testing.T) {
		f := &fakeServer{savedQuerySQL: "SELECT 1", savedQueryParameters: noDefault}
		srv := f.start(t)

		_, err := runRdsh(t, srv, "", "query", "update", "7", "SELECT {{since}}", "--schedule-interval", "1d")
		if err == nil {
			t.Fatal("error = nil, want the schedule refused")
		}
		if !strings.Contains(err.Error(), "{{since}}") {
			t.Errorf("error = %v, want it to name {{since}}", err)
		}
		assertNotUpdated(t, f)
	})
}

// TestQueryUpdateLeavesAnUnreadableScheduleAlone keeps a schedule rdsh
// cannot read from getting in the way of an edit that does not touch it.
func TestQueryUpdateLeavesAnUnreadableScheduleAlone(t *testing.T) {
	f := &fakeServer{savedQuerySchedule: map[string]any{"interval": "86400"}}
	srv := f.start(t)

	if _, err := runRdsh(t, srv, "", "query", "update", "7", "--name", "renamed"); err != nil {
		t.Fatalf("query update error = %v", err)
	}
	if schedule, ok := sentSchedule(t, f, updatedBody); ok {
		t.Errorf("updated schedule = %v, want no schedule key", schedule)
	}
}

// TestQueryScheduleHelp holds the help of both commands to what a schedule
// costs and what its times mean, which is what an agent reads before
// passing the flag.
func TestQueryScheduleHelp(t *testing.T) {
	for _, command := range []string{"create", "update"} {
		t.Run(command, func(t *testing.T) {
			out, err := runRdsh(t, nil, "", "query", command, "--help")
			if err != nil {
				t.Fatalf("query %s --help error = %v", command, err)
			}
			for _, want := range []string{"repeatedly", "UTC", "--schedule-interval"} {
				if !strings.Contains(out, want) {
					t.Errorf("query %s --help does not mention %q", command, want)
				}
			}
		})
	}
}
