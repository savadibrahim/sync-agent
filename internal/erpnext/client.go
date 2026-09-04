// Package erpnext is a small REST client for a Frappe/ERPNext site. It
// handshakes with the site using an OAuth client id/secret (or an API
// key/secret pair) and exposes just enough of the resource API to sync flat
// documents.
package erpnext

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/savad/sync-agent/internal/config"
)

// StandardFields are always present on a Frappe document.
var StandardFields = []Field{
	{Fieldname: "name", Label: "ID", Fieldtype: "Data"},
	{Fieldname: "owner", Label: "Created By", Fieldtype: "Link"},
	{Fieldname: "creation", Label: "Created On", Fieldtype: "Datetime"},
	{Fieldname: "modified", Label: "Last Updated On", Fieldtype: "Datetime"},
	{Fieldname: "modified_by", Label: "Last Updated By", Fieldtype: "Link"},
	{Fieldname: "docstatus", Label: "Document Status", Fieldtype: "Int"},
	{Fieldname: "idx", Label: "Index", Fieldtype: "Int"},
}

// Field describes one docfield of a DocType.
type Field struct {
	Fieldname string `json:"fieldname"`
	Label     string `json:"label"`
	Fieldtype string `json:"fieldtype"`
}

// Doc is a document as returned by the resource API.
type Doc map[string]any

// APIError carries the HTTP status and message returned by the site.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("erpnext returned %d: %s", e.Status, e.Message)
}

// NotFound reports whether the error is a 404 from the site.
func NotFound(err error) bool {
	var apiErr *APIError
	if ok := asAPIError(err, &apiErr); ok {
		return apiErr.Status == http.StatusNotFound
	}
	return false
}

func asAPIError(err error, target **APIError) bool {
	for err != nil {
		if e, ok := err.(*APIError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// Client talks to one ERPNext site.
type Client struct {
	cfg  config.ERPNext
	http *http.Client

	mu    sync.Mutex
	token string
}

// New builds a client for the given settings.
func New(cfg config.ERPNext) (*Client, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" {
		return nil, fmt.Errorf("erpnext site url is required")
	}
	if !strings.HasPrefix(cfg.BaseURL, "http://") && !strings.HasPrefix(cfg.BaseURL, "https://") {
		cfg.BaseURL = "https://" + cfg.BaseURL
	}
	if cfg.AuthMode == "" {
		cfg.AuthMode = config.AuthClientCredentials
	}
	switch cfg.AuthMode {
	case config.AuthClientCredentials:
		if cfg.ClientID == "" || cfg.ClientSecret == "" {
			return nil, fmt.Errorf("client id and client secret are required")
		}
	case config.AuthPassword:
		if cfg.ClientID == "" || cfg.ClientSecret == "" {
			return nil, fmt.Errorf("client id and client secret are required")
		}
		if cfg.Username == "" || cfg.Password == "" {
			return nil, fmt.Errorf("username and password are required for the password grant")
		}
	case config.AuthAPIKey:
		if cfg.APIKey == "" || cfg.APISecret == "" {
			return nil, fmt.Errorf("api key and api secret are required")
		}
	default:
		return nil, fmt.Errorf("unknown auth mode %q", cfg.AuthMode)
	}
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: 60 * time.Second},
	}, nil
}

// Test confirms the credentials work and returns the logged in user.
func (c *Client) Test(ctx context.Context) (string, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/method/frappe.auth.get_logged_user", nil, nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("decode logged user: %w", err)
	}
	return out.Message, nil
}

// Doctypes lists the non child DocTypes on the site.
func (c *Client) Doctypes(ctx context.Context) ([]string, error) {
	q := url.Values{}
	q.Set("fields", `["name"]`)
	q.Set("filters", `[["istable","=",0]]`)
	q.Set("limit_page_length", "0")
	q.Set("order_by", "name asc")
	body, err := c.do(ctx, http.MethodGet, "/api/resource/DocType", q, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode doctype list: %w", err)
	}
	names := make([]string, 0, len(out.Data))
	for _, d := range out.Data {
		names = append(names, d.Name)
	}
	return names, nil
}

// Fields lists the standard and custom fields of one DocType.
func (c *Client) Fields(ctx context.Context, doctype string) ([]Field, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/resource/DocType/"+url.PathEscape(doctype), nil, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data struct {
			Fields []Field `json:"fields"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode doctype %s: %w", doctype, err)
	}
	fields := append([]Field{}, StandardFields...)
	for _, f := range out.Data.Fields {
		if f.Fieldname == "" {
			continue
		}
		switch f.Fieldtype {
		case "Section Break", "Column Break", "Tab Break", "HTML", "Button", "Table", "Table MultiSelect":
			continue
		}
		fields = append(fields, f)
	}
	return fields, nil
}

// ListChanged returns documents modified after since, oldest first. An empty
// since fetches everything. Pass a nil fields slice to get every field.
func (c *Client) ListChanged(ctx context.Context, doctype string, fields []string, since string, offset, pageLength int) ([]Doc, error) {
	q := url.Values{}
	if len(fields) > 0 {
		encoded, err := json.Marshal(fields)
		if err != nil {
			return nil, fmt.Errorf("encode field list: %w", err)
		}
		q.Set("fields", string(encoded))
	} else {
		q.Set("fields", `["*"]`)
	}
	if since != "" {
		filters, err := json.Marshal([][]any{{"modified", ">", since}})
		if err != nil {
			return nil, fmt.Errorf("encode filters: %w", err)
		}
		q.Set("filters", string(filters))
	}
	q.Set("order_by", "modified asc")
	q.Set("limit_start", strconv.Itoa(offset))
	q.Set("limit_page_length", strconv.Itoa(pageLength))
	body, err := c.do(ctx, http.MethodGet, "/api/resource/"+url.PathEscape(doctype), q, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data []Doc `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode %s list: %w", doctype, err)
	}
	return out.Data, nil
}

// Get fetches one document. The bool is false when the document is missing.
func (c *Client) Get(ctx context.Context, doctype, name string) (Doc, bool, error) {
	path := "/api/resource/" + url.PathEscape(doctype) + "/" + url.PathEscape(name)
	body, err := c.do(ctx, http.MethodGet, path, nil, nil)
	if NotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out struct {
		Data Doc `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, false, fmt.Errorf("decode %s %s: %w", doctype, name, err)
	}
	return out.Data, true, nil
}

// Create inserts a new document and returns it as stored.
func (c *Client) Create(ctx context.Context, doctype string, doc Doc) (Doc, error) {
	return c.writeDoc(ctx, http.MethodPost, "/api/resource/"+url.PathEscape(doctype), doc)
}

// Update patches an existing document and returns it as stored.
func (c *Client) Update(ctx context.Context, doctype, name string, doc Doc) (Doc, error) {
	path := "/api/resource/" + url.PathEscape(doctype) + "/" + url.PathEscape(name)
	return c.writeDoc(ctx, http.MethodPut, path, doc)
}

func (c *Client) writeDoc(ctx context.Context, method, path string, doc Doc) (Doc, error) {
	payload, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode document: %w", err)
	}
	body, err := c.do(ctx, method, path, nil, payload)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data Doc `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode saved document: %w", err)
	}
	return out.Data, nil
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body []byte) ([]byte, error) {
	data, status, err := c.attempt(ctx, method, path, query, body)
	if err != nil {
		return nil, err
	}
	// A stale bearer token is the common cause of a 401, so drop it and retry once.
	if status == http.StatusUnauthorized && c.cfg.AuthMode != config.AuthAPIKey {
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
		data, status, err = c.attempt(ctx, method, path, query, body)
		if err != nil {
			return nil, err
		}
	}
	if status < 200 || status > 299 {
		return nil, &APIError{Status: status, Message: message(data)}
	}
	return data, nil
}

func (c *Client) attempt(ctx context.Context, method, path string, query url.Values, body []byte) ([]byte, int, error) {
	auth, err := c.authorization(ctx)
	if err != nil {
		return nil, 0, err
	}
	endpoint := c.cfg.BaseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", auth)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("call %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("read response from %s: %w", endpoint, err)
	}
	return data, resp.StatusCode, nil
}

func (c *Client) authorization(ctx context.Context) (string, error) {
	if c.cfg.AuthMode == config.AuthAPIKey {
		return "token " + c.cfg.APIKey + ":" + c.cfg.APISecret, nil
	}
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	if token != "" {
		return "Bearer " + token, nil
	}
	token, err := c.fetchToken(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return "Bearer " + token, nil
}

func (c *Client) fetchToken(ctx context.Context) (string, error) {
	form := url.Values{}
	form.Set("client_id", c.cfg.ClientID)
	form.Set("client_secret", c.cfg.ClientSecret)
	if c.cfg.AuthMode == config.AuthPassword {
		form.Set("grant_type", "password")
		form.Set("username", c.cfg.Username)
		form.Set("password", c.cfg.Password)
	} else {
		form.Set("grant_type", "client_credentials")
	}
	endpoint := c.cfg.BaseURL + "/api/method/frappe.integrations.oauth2.get_token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("request token: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &APIError{Status: resp.StatusCode, Message: message(data)}
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("decode token response: %w", err)
	}
	if out.AccessToken == "" {
		return "", fmt.Errorf("site did not return an access token")
	}
	return out.AccessToken, nil
}

// message pulls a readable error out of a Frappe error payload. Proxies and
// gateways answer with full HTML pages, which are reduced to their title so the
// run report stays readable.
func message(data []byte) string {
	var out struct {
		Message   string `json:"message"`
		Exception string `json:"exception"`
		Error     string `json:"error"`
		ErrorDesc string `json:"error_description"`
	}
	if err := json.Unmarshal(data, &out); err == nil {
		for _, candidate := range []string{out.ErrorDesc, out.Exception, out.Message, out.Error} {
			if candidate != "" {
				return trim(candidate)
			}
		}
	}
	body := strings.TrimSpace(string(data))
	if strings.HasPrefix(body, "<") {
		if title := htmlTitle(body); title != "" {
			return title + " (the site answered with an HTML page, not the REST API)"
		}
		return "the site answered with an HTML page, not the REST API"
	}
	return trim(body)
}

func htmlTitle(body string) string {
	lower := strings.ToLower(body)
	start := strings.Index(lower, "<title>")
	if start < 0 {
		return ""
	}
	start += len("<title>")
	end := strings.Index(lower[start:], "</title>")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(body[start : start+end])
}

func trim(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[:300] + "..."
	}
	if s == "" {
		return "no response body"
	}
	return s
}
