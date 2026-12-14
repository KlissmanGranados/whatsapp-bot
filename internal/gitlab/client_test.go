package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"whatsapp-bot/internal/command"
)

type recorded struct {
	method string
	uri    string
	token  string
}

func newServer(t *testing.T, status int, body string) (*httptest.Server, *[]recorded) {
	t.Helper()
	var calls []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, recorded{method: r.Method, uri: r.RequestURI, token: r.Header.Get("PRIVATE-TOKEN")})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func newClient(t *testing.T, rawBase string) *Client {
	t.Helper()
	base, err := url.Parse(rawBase)
	if err != nil {
		t.Fatal(err)
	}
	return NewClient(base, "secret-token")
}

func TestClientCallsTheApprovalEndpoints(t *testing.T) {
	mr := command.MergeRequest{ProjectPath: "group/sub/project", IID: 12}

	tests := []struct {
		name    string
		call    func(*Client) error
		wantURI string
	}{
		{
			name:    "approve",
			call:    func(c *Client) error { return c.Approve(context.Background(), mr) },
			wantURI: "/api/v4/projects/group%2Fsub%2Fproject/merge_requests/12/approve",
		},
		{
			name:    "unapprove",
			call:    func(c *Client) error { return c.Unapprove(context.Background(), mr) },
			wantURI: "/api/v4/projects/group%2Fsub%2Fproject/merge_requests/12/unapprove",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, calls := newServer(t, http.StatusCreated, `{"id":1}`)

			if err := tt.call(newClient(t, srv.URL)); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(*calls) != 1 {
				t.Fatalf("got %d requests, want 1", len(*calls))
			}
			got := (*calls)[0]
			want := recorded{method: http.MethodPost, uri: tt.wantURI, token: "secret-token"}
			if got != want {
				t.Fatalf("request = %+v, want %+v", got, want)
			}
		})
	}
}

func TestClientHonoursBasePath(t *testing.T) {
	srv, calls := newServer(t, http.StatusOK, `{}`)

	err := newClient(t, srv.URL+"/gitlab/").Approve(context.Background(), command.MergeRequest{ProjectPath: "g/p", IID: 1})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := (*calls)[0].uri, "/gitlab/api/v4/projects/g%2Fp/merge_requests/1/approve"; got != want {
		t.Fatalf("uri = %q, want %q", got, want)
	}
}

func TestClientReturnsAPIError(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantMessage string
	}{
		{name: "string message", status: http.StatusUnauthorized, body: `{"message":"401 Unauthorized"}`, wantMessage: "401 Unauthorized"},
		{name: "error field", status: http.StatusForbidden, body: `{"error":"insufficient_scope"}`, wantMessage: "insufficient_scope"},
		{name: "structured message", status: http.StatusBadRequest, body: `{"message":{"base":["bad"]}}`, wantMessage: `{"base":["bad"]}`},
		{name: "non json body", status: http.StatusNotFound, body: `<html>nope</html>`, wantMessage: "Not Found"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := newServer(t, tt.status, tt.body)

			err := newClient(t, srv.URL).Approve(context.Background(), command.MergeRequest{ProjectPath: "g/p", IID: 1})

			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %v, want *APIError", err)
			}
			if apiErr.StatusCode != tt.status || apiErr.Message != tt.wantMessage {
				t.Fatalf("APIError = %+v, want status %d message %q", apiErr, tt.status, tt.wantMessage)
			}
		})
	}
}

// approvalsServer serves /user and the approvals of merge request g/p!1.
func approvalsServer(t *testing.T, approvedBy string) (*httptest.Server, *[]string) {
	t.Helper()
	var uris []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uris = append(uris, r.Method+" "+r.RequestURI)
		if r.Header.Get("PRIVATE-TOKEN") != "secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.RequestURI {
		case "/api/v4/user":
			_, _ = w.Write([]byte(`{"id":42,"username":"bot"}`))
		case "/api/v4/projects/g%2Fp/merge_requests/1/approvals":
			_, _ = w.Write([]byte(`{"approved":true,"approved_by":[` + approvedBy + `]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"404 Not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &uris
}

func TestIsApprovedByMe(t *testing.T) {
	mr := command.MergeRequest{ProjectPath: "g/p", IID: 1}

	tests := []struct {
		name       string
		approvedBy string
		want       bool
	}{
		{name: "approved by the token user", approvedBy: `{"user":{"id":7}},{"user":{"id":42}}`, want: true},
		{name: "approved only by someone else", approvedBy: `{"user":{"id":7}}`, want: false},
		{name: "not approved", approvedBy: ``, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := approvalsServer(t, tt.approvedBy)

			got, err := newClient(t, srv.URL).IsApprovedByMe(context.Background(), mr)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("IsApprovedByMe() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsApprovedByMeResolvesTheUserOnce(t *testing.T) {
	srv, uris := approvalsServer(t, ``)
	c := newClient(t, srv.URL)
	mr := command.MergeRequest{ProjectPath: "g/p", IID: 1}

	for range 2 {
		if _, err := c.IsApprovedByMe(context.Background(), mr); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	want := []string{
		"GET /api/v4/user",
		"GET /api/v4/projects/g%2Fp/merge_requests/1/approvals",
		"GET /api/v4/projects/g%2Fp/merge_requests/1/approvals",
	}
	if fmt.Sprint(*uris) != fmt.Sprint(want) {
		t.Fatalf("requests = %q, want %q", *uris, want)
	}
}

func TestIsApprovedByMeReportsMissingMergeRequest(t *testing.T) {
	srv, _ := approvalsServer(t, ``)

	_, err := newClient(t, srv.URL).IsApprovedByMe(context.Background(), command.MergeRequest{ProjectPath: "g/p", IID: 99})

	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("error = %v, want APIError 404", err)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	target, targetCalls := newServer(t, http.StatusOK, `{}`)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)

	err := newClient(t, redirector.URL).Approve(context.Background(), command.MergeRequest{ProjectPath: "g/p", IID: 1})

	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("error = %v, want APIError with status 307", err)
	}
	if len(*targetCalls) != 0 {
		t.Fatalf("redirect target received %d requests; the token would have leaked", len(*targetCalls))
	}
}
