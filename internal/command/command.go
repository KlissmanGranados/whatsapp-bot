// Package command parses the chat commands the bot understands.
package command

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Kind is the command requested by a message.
type Kind int

const (
	// Verify approves one or more merge requests.
	Verify Kind = iota + 1
	// ListCommands shows the available commands and their documentation.
	ListCommands
)

// MergeRequest identifies a merge request inside a GitLab instance.
type MergeRequest struct {
	ProjectPath string // full project path, e.g. "group/subgroup/project"
	IID         int    // project-scoped merge request number
}

// String renders the merge request using GitLab's reference syntax.
func (m MergeRequest) String() string {
	return fmt.Sprintf("%s!%d", m.ProjectPath, m.IID)
}

// LinkError reports a link of a /verificar command that was rejected.
type LinkError struct {
	Link string
	Err  error
}

func (e LinkError) Error() string { return e.Link + ": " + e.Err.Error() }

// Command is a parsed chat command. For Verify, MRs holds the valid merge
// requests in the order they were given (without duplicates) and Invalid the
// rejected links.
type Command struct {
	Kind    Kind
	MRs     []MergeRequest
	Invalid []LinkError
}

// User-facing errors. Their text is sent back to the chat.
var (
	ErrUnknownCommand = errors.New("comando desconocido")
	ErrUsage          = errors.New("uso: /verificar <link del MR>, <link del MR>, ...")
	ErrInvalidLink    = errors.New("link de merge request inválido")
)

// mrPath matches "/<project path>/-/merge_requests/<iid>" with an optional
// trailing tab such as "/diffs" and an optional trailing slash.
var mrPath = regexp.MustCompile(`^/(.+)/-/merge_requests/([0-9]+)(?:/[a-z_]+)?/?$`)

// Parse turns a chat message into a Command. Links are accepted only when
// they point to a merge request on the GitLab instance at base. The error is
// ErrUnknownCommand or ErrUsage; per-link problems go to Command.Invalid.
func Parse(text string, base *url.URL) (Command, error) {
	name, args := strings.TrimSpace(text), ""
	if i := strings.IndexFunc(name, unicode.IsSpace); i >= 0 {
		name, args = name[:i], name[i:]
	}

	switch strings.ToLower(name) {
	case "/comandos":
		return Command{Kind: ListCommands}, nil
	case "/verificar":
		return parseVerify(args, base)
	default:
		return Command{}, ErrUnknownCommand
	}
}

func parseVerify(args string, base *url.URL) (Command, error) {
	// Links are separated by commas; whitespace and new lines are tolerated.
	links := strings.FieldsFunc(args, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	if len(links) == 0 {
		return Command{}, ErrUsage
	}

	cmd := Command{Kind: Verify}
	seen := make(map[MergeRequest]bool, len(links))
	for _, link := range links {
		mr, err := ParseMergeRequestURL(link, base)
		if err != nil {
			cmd.Invalid = append(cmd.Invalid, LinkError{Link: link, Err: err})
			continue
		}
		if !seen[mr] {
			seen[mr] = true
			cmd.MRs = append(cmd.MRs, mr)
		}
	}
	return cmd, nil
}

// ParseMergeRequestURL validates that raw is a merge request link on the
// GitLab instance at base and extracts its project path and IID.
func ParseMergeRequestURL(raw string, base *url.URL) (MergeRequest, error) {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return MergeRequest{}, fmt.Errorf("%w: no es una URL válida", ErrInvalidLink)
	}
	if !strings.EqualFold(u.Scheme, base.Scheme) || !strings.EqualFold(u.Host, base.Host) || u.User != nil {
		return MergeRequest{}, fmt.Errorf("%w: debe ser de %s://%s", ErrInvalidLink, base.Scheme, base.Host)
	}

	path := u.Path
	if prefix := strings.TrimRight(base.Path, "/"); prefix != "" {
		if !strings.HasPrefix(path, prefix+"/") {
			return MergeRequest{}, fmt.Errorf("%w: no apunta a un merge request", ErrInvalidLink)
		}
		path = strings.TrimPrefix(path, prefix)
	}

	m := mrPath.FindStringSubmatch(path)
	if m == nil {
		return MergeRequest{}, fmt.Errorf("%w: no apunta a un merge request", ErrInvalidLink)
	}

	project := m[1]
	for _, segment := range strings.Split(project, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return MergeRequest{}, fmt.Errorf("%w: ruta de proyecto inválida", ErrInvalidLink)
		}
	}

	iid, err := strconv.Atoi(m[2])
	if err != nil || iid <= 0 {
		return MergeRequest{}, fmt.Errorf("%w: número de merge request inválido", ErrInvalidLink)
	}

	return MergeRequest{ProjectPath: project, IID: iid}, nil
}
