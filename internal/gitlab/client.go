// Package gitlab is a minimal GitLab REST client for merge request approvals.
package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"whatsapp-bot/internal/command"
)

const requestTimeout = 15 * time.Second

// APIError is a non-2xx response from GitLab.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gitlab: status %d: %s", e.StatusCode, e.Message)
}

// Client approves and unapproves merge requests with a personal, project or
// group access token.
type Client struct {
	base  *url.URL
	token string
	http  *http.Client

	mu     sync.Mutex
	userID int64 // token owner, resolved on first use
}

// NewClient returns a client for the GitLab instance at base.
func NewClient(base *url.URL, token string) *Client {
	return &Client{
		base:  base,
		token: token,
		http: &http.Client{
			Timeout: requestTimeout,
			// Never follow redirects: Go would forward the PRIVATE-TOKEN
			// header to whatever host the redirect points to.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Approve approves the merge request as the token's user.
func (c *Client) Approve(ctx context.Context, mr command.MergeRequest) error {
	return c.do(ctx, http.MethodPost, mrPath(mr)+"/approve", nil)
}

// Unapprove removes the token user's approval from the merge request.
func (c *Client) Unapprove(ctx context.Context, mr command.MergeRequest) error {
	return c.do(ctx, http.MethodPost, mrPath(mr)+"/unapprove", nil)
}

// IsApprovedByMe reports whether the token's user has approved the merge request.
func (c *Client) IsApprovedByMe(ctx context.Context, mr command.MergeRequest) (bool, error) {
	me, err := c.currentUserID(ctx)
	if err != nil {
		return false, err
	}

	var approvals struct {
		ApprovedBy []struct {
			User struct {
				ID int64 `json:"id"`
			} `json:"user"`
		} `json:"approved_by"`
	}
	if err := c.do(ctx, http.MethodGet, mrPath(mr)+"/approvals", &approvals); err != nil {
		return false, err
	}
	for _, a := range approvals.ApprovedBy {
		if a.User.ID == me {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) currentUserID(ctx context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userID != 0 {
		return c.userID, nil
	}

	var user struct {
		ID int64 `json:"id"`
	}
	if err := c.do(ctx, http.MethodGet, "/user", &user); err != nil {
		return 0, err
	}
	if user.ID == 0 {
		return 0, errors.New("gitlab: /user returned no id")
	}
	c.userID = user.ID
	return c.userID, nil
}

func mrPath(mr command.MergeRequest) string {
	return fmt.Sprintf("/projects/%s/merge_requests/%d", url.PathEscape(mr.ProjectPath), mr.IID)
}

// do calls the API at path (relative to /api/v4) and decodes a successful
// JSON response into out when out is not nil.
func (c *Client) do(ctx context.Context, method, path string, out any) error {
	endpoint := strings.TrimRight(c.base.String(), "/") + "/api/v4" + path

	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return fmt.Errorf("gitlab: build request: %w", err)
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("gitlab: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	body := io.LimitReader(resp.Body, 1<<20)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(body, 4096))
		return &APIError{StatusCode: resp.StatusCode, Message: errorMessage(resp.StatusCode, msg)}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, body)
		return nil
	}
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return fmt.Errorf("gitlab: decode %s response: %w", path, err)
	}
	return nil
}

// errorMessage extracts GitLab's "message" or "error" field from an error body.
func errorMessage(status int, body []byte) string {
	var payload struct {
		Message any    `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil {
		switch msg := payload.Message.(type) {
		case string:
			if msg != "" {
				return msg
			}
		case nil:
		default:
			if encoded, err := json.Marshal(msg); err == nil {
				return string(encoded)
			}
		}
		if payload.Error != "" {
			return payload.Error
		}
	}
	return http.StatusText(status)
}
