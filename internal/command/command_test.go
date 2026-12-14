package command

import (
	"errors"
	"net/url"
	"reflect"
	"testing"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestParse(t *testing.T) {
	base := mustURL(t, "https://gitlab.example.com")
	mr := func(project string, iid int) MergeRequest { return MergeRequest{ProjectPath: project, IID: iid} }

	tests := []struct {
		name        string
		text        string
		want        Command
		wantInvalid []string // rejected links, in order
		wantErr     error
	}{
		{
			name: "verify with one link",
			text: "/verificar https://gitlab.example.com/group/project/-/merge_requests/12",
			want: Command{Kind: Verify, MRs: []MergeRequest{mr("group/project", 12)}},
		},
		{
			name: "verify with comma separated links keeps their order",
			text: "/verificar https://gitlab.example.com/a/b/-/merge_requests/1, https://gitlab.example.com/c/d/-/merge_requests/2,https://gitlab.example.com/e/f/-/merge_requests/3",
			want: Command{Kind: Verify, MRs: []MergeRequest{mr("a/b", 1), mr("c/d", 2), mr("e/f", 3)}},
		},
		{
			name: "links on new lines are accepted",
			text: "/verificar\nhttps://gitlab.example.com/a/b/-/merge_requests/1,\nhttps://gitlab.example.com/c/d/-/merge_requests/2",
			want: Command{Kind: Verify, MRs: []MergeRequest{mr("a/b", 1), mr("c/d", 2)}},
		},
		{
			name: "duplicated merge requests are verified once",
			text: "/verificar https://gitlab.example.com/a/b/-/merge_requests/1, https://gitlab.example.com/a/b/-/merge_requests/1/diffs",
			want: Command{Kind: Verify, MRs: []MergeRequest{mr("a/b", 1)}},
		},
		{
			name: "command name is case insensitive",
			text: "  /VERIFICAR   https://gitlab.example.com/group/project/-/merge_requests/3  ",
			want: Command{Kind: Verify, MRs: []MergeRequest{mr("group/project", 3)}},
		},
		{
			name: "nested subgroups, a tab suffix and a query string are accepted",
			text: "/verificar https://gitlab.example.com/a/b/c/-/merge_requests/7/diffs?commit_id=abc#note_1",
			want: Command{Kind: Verify, MRs: []MergeRequest{mr("a/b/c", 7)}},
		},
		{
			name:        "invalid links are reported and valid ones kept",
			text:        "/verificar https://evil.example.com/a/b/-/merge_requests/1, https://gitlab.example.com/a/b/-/merge_requests/2, nada",
			want:        Command{Kind: Verify, MRs: []MergeRequest{mr("a/b", 2)}},
			wantInvalid: []string{"https://evil.example.com/a/b/-/merge_requests/1", "nada"},
		},
		{
			name: "list commands",
			text: "/comandos",
			want: Command{Kind: ListCommands},
		},
		{
			name: "list commands ignores arguments",
			text: "/Comandos por favor",
			want: Command{Kind: ListCommands},
		},
		{
			name:    "revoke is no longer available",
			text:    "/revokar https://gitlab.example.com/group/project/-/merge_requests/12",
			wantErr: ErrUnknownCommand,
		},
		{
			name:    "unknown command is reported",
			text:    "/borrar",
			wantErr: ErrUnknownCommand,
		},
		{
			name:    "verify without links shows usage",
			text:    "/verificar",
			wantErr: ErrUsage,
		},
		{
			name:    "verify with only commas shows usage",
			text:    "/verificar , ,",
			wantErr: ErrUsage,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.text, base)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Parse() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse() unexpected error: %v", err)
			}

			var invalid []string
			for _, e := range got.Invalid {
				if !errors.Is(e.Err, ErrInvalidLink) {
					t.Errorf("invalid link %q error = %v, want %v", e.Link, e.Err, ErrInvalidLink)
				}
				invalid = append(invalid, e.Link)
			}
			if !reflect.DeepEqual(invalid, tt.wantInvalid) {
				t.Errorf("invalid links = %q, want %q", invalid, tt.wantInvalid)
			}

			got.Invalid = nil
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Parse() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseMergeRequestURL(t *testing.T) {
	base := mustURL(t, "https://gitlab.example.com")

	invalid := map[string]string{
		"another host":         "https://evil.example.com/group/project/-/merge_requests/12",
		"plain http":           "http://gitlab.example.com/group/project/-/merge_requests/12",
		"credentials":          "https://user:pass@gitlab.example.com/group/project/-/merge_requests/12",
		"not a merge request":  "https://gitlab.example.com/group/project/-/issues/12",
		"merge request zero":   "https://gitlab.example.com/group/project/-/merge_requests/0",
		"dot segments":         "https://gitlab.example.com/group/../other/-/merge_requests/12",
		"encoded dot segments": "https://gitlab.example.com/group/%2e%2e/other/-/merge_requests/12",
		"relative link":        "group/project/-/merge_requests/12",
	}
	for name, link := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseMergeRequestURL(link, base); !errors.Is(err, ErrInvalidLink) {
				t.Fatalf("error = %v, want %v", err, ErrInvalidLink)
			}
		})
	}
}

func TestParseMergeRequestURLWithBasePath(t *testing.T) {
	base := mustURL(t, "https://example.com/gitlab")

	got, err := ParseMergeRequestURL("https://example.com/gitlab/group/project/-/merge_requests/5", base)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := (MergeRequest{ProjectPath: "group/project", IID: 5}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	if _, err := ParseMergeRequestURL("https://example.com/group/project/-/merge_requests/5", base); !errors.Is(err, ErrInvalidLink) {
		t.Fatalf("link outside the base path: error = %v, want %v", err, ErrInvalidLink)
	}
}

func TestMergeRequestString(t *testing.T) {
	mr := MergeRequest{ProjectPath: "group/project", IID: 12}
	if got := mr.String(); got != "group/project!12" {
		t.Fatalf("String() = %q", got)
	}
}
