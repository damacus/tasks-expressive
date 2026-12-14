package googlesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultAuthURL     = "https://accounts.google.com/o/oauth2/v2/auth"
	DefaultTokenURL    = "https://oauth2.googleapis.com/token"
	DefaultUserInfoURL = "https://www.googleapis.com/oauth2/v2/userinfo"
	DefaultBaseURL     = "https://tasks.googleapis.com/tasks/v1"
	GoogleOAuthScopes  = "https://www.googleapis.com/auth/tasks https://www.googleapis.com/auth/userinfo.email"
)

// APIError represents an HTTP or OAuth error returned by Google endpoints.
type APIError struct {
	StatusCode  int
	Code        string
	Description string
}

func (e *APIError) Error() string {
	if e.Code != "" && e.Description != "" {
		return fmt.Sprintf("google api error (status %d, %s): %s", e.StatusCode, e.Code, e.Description)
	}
	if e.Code != "" {
		return fmt.Sprintf("google api error (status %d, %s)", e.StatusCode, e.Code)
	}
	return fmt.Sprintf("google api error (status %d)", e.StatusCode)
}

// IsAuthExpired reports whether the error indicates revoked/expired Google authorization.
func (e *APIError) IsAuthExpired() bool {
	if e == nil {
		return false
	}
	return e.StatusCode == http.StatusUnauthorized || strings.EqualFold(e.Code, "invalid_grant")
}

// IsNotFound reports whether the remote Google resource no longer exists.
func (e *APIError) IsNotFound() bool {
	if e == nil {
		return false
	}
	return e.StatusCode == http.StatusNotFound || e.StatusCode == http.StatusGone
}

func isAuthExpiredErr(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.IsAuthExpired()
}

func isNotFoundErr(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.IsNotFound()
}

// TokenResponse represents an OAuth2 token exchange or refresh payload from Google.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
}

// GoogleTaskList represents a Google Tasks v1 TaskList resource.
type GoogleTaskList struct {
	ID      string `json:"id"`
	ETag    string `json:"etag"`
	Title   string `json:"title"`
	Updated string `json:"updated"`
}

func (l GoogleTaskList) UpdatedTime() *time.Time {
	return parseGoogleTime(l.Updated)
}

// GoogleTask represents a Google Tasks v1 Task resource (top-level task or subtask).
type GoogleTask struct {
	ID        string `json:"id"`
	ETag      string `json:"etag"`
	Title     string `json:"title"`
	Updated   string `json:"updated"`
	Parent    string `json:"parent"`
	Position  string `json:"position"`
	Notes     string `json:"notes"`
	Status    string `json:"status"` // "needsAction" or "completed"
	Due       string `json:"due"`
	Completed string `json:"completed"`
	Deleted   bool   `json:"deleted"`
	Hidden    bool   `json:"hidden"`
}

func (t GoogleTask) UpdatedTime() *time.Time {
	return parseGoogleTime(t.Updated)
}

func (t GoogleTask) CompletedTime() *time.Time {
	return parseGoogleTime(t.Completed)
}

// TaskWritePayload is sent to Google Tasks create/patch endpoints.
type TaskWritePayload struct {
	Title     string
	Notes     string
	DueDate   *string // "YYYY-MM-DD" or nil
	Completed bool
	CompletedAt *time.Time
}

type Client struct {
	httpClient   *http.Client
	clientID     string
	clientSecret string
	redirectURL  string
	authURL      string
	tokenURL     string
	userInfoURL  string
	baseURL      string
}

func newClient(clientID, clientSecret, redirectURL, authURL, tokenURL, userInfoURL, baseURL string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	if authURL == "" {
		authURL = DefaultAuthURL
	}
	if tokenURL == "" {
		tokenURL = DefaultTokenURL
	}
	if userInfoURL == "" {
		userInfoURL = DefaultUserInfoURL
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		httpClient:   hc,
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURL:  redirectURL,
		authURL:      strings.TrimRight(authURL, "/"),
		tokenURL:     strings.TrimRight(tokenURL, "/"),
		userInfoURL:  strings.TrimRight(userInfoURL, "/"),
		baseURL:      strings.TrimRight(baseURL, "/"),
	}
}

func (c *Client) AuthorizeURL(state, codeVerifier string) string {
	v := url.Values{}
	v.Set("client_id", c.clientID)
	v.Set("redirect_uri", c.redirectURL)
	v.Set("response_type", "code")
	v.Set("scope", GoogleOAuthScopes)
	v.Set("access_type", "offline")
	v.Set("prompt", "consent")
	v.Set("state", state)
	v.Set("code_challenge", pkceS256Challenge(codeVerifier))
	v.Set("code_challenge_method", "S256")
	return c.authURL + "?" + v.Encode()
}

func (c *Client) ExchangeCode(ctx context.Context, code, codeVerifier string) (TokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	form.Set("redirect_uri", c.redirectURL)
	form.Set("code_verifier", codeVerifier)
	return c.postTokenForm(ctx, form)
}

func (c *Client) RefreshToken(ctx context.Context, refreshToken string) (TokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	return c.postTokenForm(ctx, form)
}

func (c *Client) postTokenForm(ctx context.Context, form url.Values) (TokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("google token request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return TokenResponse{}, fmt.Errorf("read google token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return TokenResponse{}, parseGoogleError(resp.StatusCode, body)
	}

	var out TokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return TokenResponse{}, fmt.Errorf("decode google token response: %w", err)
	}
	if out.AccessToken == "" {
		return TokenResponse{}, errors.New("google token response missing access_token")
	}
	return out, nil
}

func (c *Client) FetchUserEmail(ctx context.Context, accessToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.userInfoURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("google userinfo request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read google userinfo response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", parseGoogleError(resp.StatusCode, body)
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("decode google userinfo: %w", err)
	}
	return strings.TrimSpace(payload.Email), nil
}

func (c *Client) ListTaskLists(ctx context.Context, accessToken string) ([]GoogleTaskList, error) {
	var all []GoogleTaskList
	pageToken := ""
	for page := 0; page < 50; page++ {
		q := url.Values{}
		q.Set("maxResults", "100")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		endpoint := c.baseURL + "/users/@me/lists?" + q.Encode()
		var res struct {
			Items         []GoogleTaskList `json:"items"`
			NextPageToken string           `json:"nextPageToken"`
		}
		if err := c.doJSON(ctx, http.MethodGet, endpoint, accessToken, nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}
	return all, nil
}

func (c *Client) CreateTaskList(ctx context.Context, accessToken, title string) (GoogleTaskList, error) {
	endpoint := c.baseURL + "/users/@me/lists"
	var out GoogleTaskList
	if err := c.doJSON(ctx, http.MethodPost, endpoint, accessToken, map[string]string{"title": title}, &out); err != nil {
		return GoogleTaskList{}, err
	}
	return out, nil
}

func (c *Client) UpdateTaskList(ctx context.Context, accessToken, googleListID, title string) (GoogleTaskList, error) {
	endpoint := c.baseURL + "/users/@me/lists/" + url.PathEscape(googleListID)
	var out GoogleTaskList
	if err := c.doJSON(ctx, http.MethodPatch, endpoint, accessToken, map[string]string{"title": title}, &out); err != nil {
		return GoogleTaskList{}, err
	}
	return out, nil
}

func (c *Client) DeleteTaskList(ctx context.Context, accessToken, googleListID string) error {
	endpoint := c.baseURL + "/users/@me/lists/" + url.PathEscape(googleListID)
	err := c.doJSON(ctx, http.MethodDelete, endpoint, accessToken, nil, nil)
	if isNotFoundErr(err) {
		return nil
	}
	return err
}

func (c *Client) ListTasks(ctx context.Context, accessToken, googleListID string) ([]GoogleTask, error) {
	var all []GoogleTask
	pageToken := ""
	for page := 0; page < 100; page++ {
		q := url.Values{}
		q.Set("maxResults", "100")
		q.Set("showCompleted", "true")
		q.Set("showHidden", "true")
		q.Set("showDeleted", "true")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		endpoint := c.baseURL + "/lists/" + url.PathEscape(googleListID) + "/tasks?" + q.Encode()
		var res struct {
			Items         []GoogleTask `json:"items"`
			NextPageToken string       `json:"nextPageToken"`
		}
		if err := c.doJSON(ctx, http.MethodGet, endpoint, accessToken, nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}
	return all, nil
}

func (c *Client) CreateTask(ctx context.Context, accessToken, googleListID, parentGoogleTaskID string, p TaskWritePayload) (GoogleTask, error) {
	endpoint := c.baseURL + "/lists/" + url.PathEscape(googleListID) + "/tasks"
	if parentGoogleTaskID != "" {
		q := url.Values{}
		q.Set("parent", parentGoogleTaskID)
		endpoint += "?" + q.Encode()
	}

	body := map[string]any{
		"title":  p.Title,
		"status": statusString(p.Completed),
	}
	if p.Notes != "" {
		body["notes"] = p.Notes
	}
	if p.DueDate != nil && *p.DueDate != "" {
		body["due"] = *p.DueDate + "T00:00:00.000Z"
	}
	if p.Completed && p.CompletedAt != nil {
		body["completed"] = p.CompletedAt.UTC().Format(time.RFC3339Nano)
	}

	var out GoogleTask
	if err := c.doJSON(ctx, http.MethodPost, endpoint, accessToken, body, &out); err != nil {
		return GoogleTask{}, err
	}
	return out, nil
}

func (c *Client) UpdateTask(ctx context.Context, accessToken, googleListID, googleTaskID string, p TaskWritePayload) (GoogleTask, error) {
	endpoint := c.baseURL + "/lists/" + url.PathEscape(googleListID) + "/tasks/" + url.PathEscape(googleTaskID)

	body := map[string]any{
		"title":  p.Title,
		"notes":  p.Notes,
		"status": statusString(p.Completed),
	}
	if p.DueDate != nil && *p.DueDate != "" {
		body["due"] = *p.DueDate + "T00:00:00.000Z"
	} else {
		body["due"] = nil
	}
	if p.Completed {
		if p.CompletedAt != nil {
			body["completed"] = p.CompletedAt.UTC().Format(time.RFC3339Nano)
		}
	} else {
		body["completed"] = nil
	}

	var out GoogleTask
	if err := c.doJSON(ctx, http.MethodPatch, endpoint, accessToken, body, &out); err != nil {
		return GoogleTask{}, err
	}
	return out, nil
}

func (c *Client) DeleteTask(ctx context.Context, accessToken, googleListID, googleTaskID string) error {
	endpoint := c.baseURL + "/lists/" + url.PathEscape(googleListID) + "/tasks/" + url.PathEscape(googleTaskID)
	err := c.doJSON(ctx, http.MethodDelete, endpoint, accessToken, nil, nil)
	if isNotFoundErr(err) {
		return nil
	}
	return err
}

func (c *Client) doJSON(ctx context.Context, method, endpoint, accessToken string, reqBody any, dst any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("google %s %s: %w", method, endpoint, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return fmt.Errorf("read google response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseGoogleError(resp.StatusCode, raw)
	}
	if dst != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("decode google response: %w", err)
		}
	}
	return nil
}

func parseGoogleError(statusCode int, body []byte) *APIError {
	apiErr := &APIError{StatusCode: statusCode}

	// OAuth token endpoint format: {"error": "invalid_grant", "error_description": "..."}
	var oauthErr struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &oauthErr); err == nil && oauthErr.Error != "" {
		apiErr.Code = oauthErr.Error
		apiErr.Description = oauthErr.ErrorDescription
		return apiErr
	}

	// Google API format: {"error": {"code": 401, "message": "...", "status": "UNAUTHENTICATED"}}
	var gErr struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &gErr); err == nil && (gErr.Error.Status != "" || gErr.Error.Message != "") {
		apiErr.Code = gErr.Error.Status
		apiErr.Description = gErr.Error.Message
		return apiErr
	}

	msg := strings.TrimSpace(string(body))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	apiErr.Description = msg
	return apiErr
}

func statusString(completed bool) string {
	if completed {
		return "completed"
	}
	return "needsAction"
}

func parseGoogleTime(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		u := t.UTC()
		return &u
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u
	}
	return nil
}

func parseGoogleDueDate(raw string) *string {
	s := strings.TrimSpace(raw)
	if len(s) < 10 {
		return nil
	}
	datePart := s[:10]
	if _, err := time.Parse("2006-01-02", datePart); err != nil {
		return nil
	}
	return &datePart
}
