package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

type apiError struct {
	StatusCode int
	Title      string
	Detail     string
	Body       string
}

func (e *apiError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Detail)
	}
	if e.Title != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Title)
	}
	if e.Body != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Body)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

func isStatus(err error, code int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.StatusCode == code
}

type secretItem struct {
	Name       string          `json:"name"`
	Values     []string        `json:"values,omitempty"`
	Settings   json.RawMessage `json:"settings,omitempty"`
	FromConfig bool            `json:"from_config,omitempty"`
	UpdatedAt  time.Time       `json:"updated_at,omitempty"`
}

type secretPage struct {
	Items      []secretItem `json:"items"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

type secretRequest struct {
	Name     string          `json:"name,omitempty"`
	Values   []string        `json:"values"`
	Settings json.RawMessage `json:"settings,omitempty"`
}

func newAPIClient(baseURL, token string, insecure bool) *apiClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in via --insecure / STRANGSIBLE_INSECURE
	}
	return &apiClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: tr,
		},
	}
}

func (c *apiClient) doJSON(ctx context.Context, method, path string, reqBody, respBody any) error {
	var body io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		ae := &apiError{
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(data)),
		}
		var problem struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(data, &problem) == nil {
			ae.Title = problem.Title
			ae.Detail = problem.Detail
		}
		return ae
	}

	if respBody != nil && len(data) > 0 {
		if err := json.Unmarshal(data, respBody); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func (c *apiClient) ListSecrets(ctx context.Context, project string) ([]secretItem, error) {
	var all []secretItem
	cursor := ""
	base := fmt.Sprintf("/api/v1/projects/%s/secrets", url.PathEscape(project))
	for {
		path := base
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		var page secretPage
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return all, nil
}

func (c *apiClient) GetSecret(ctx context.Context, project, name string) (*secretItem, error) {
	path := fmt.Sprintf("/api/v1/projects/%s/secrets/%s", url.PathEscape(project), url.PathEscape(name))
	var item secretItem
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func (c *apiClient) CreateSecret(ctx context.Context, project, name string, values []string, settings json.RawMessage) (*secretItem, error) {
	path := fmt.Sprintf("/api/v1/projects/%s/secrets", url.PathEscape(project))
	var item secretItem
	err := c.doJSON(ctx, http.MethodPost, path, secretRequest{
		Name:     name,
		Values:   values,
		Settings: settings,
	}, &item)
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (c *apiClient) UpdateSecret(ctx context.Context, project, name string, values []string, settings json.RawMessage) (*secretItem, error) {
	path := fmt.Sprintf("/api/v1/projects/%s/secrets/%s", url.PathEscape(project), url.PathEscape(name))
	var item secretItem
	err := c.doJSON(ctx, http.MethodPut, path, secretRequest{
		Values:   values,
		Settings: settings,
	}, &item)
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (c *apiClient) DeleteSecret(ctx context.Context, project, name string) error {
	path := fmt.Sprintf("/api/v1/projects/%s/secrets/%s", url.PathEscape(project), url.PathEscape(name))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}
