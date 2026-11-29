package composeupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	http *http.Client
}

func NewClient(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		IdleConnTimeout: 20 * time.Second,
	}
	return &Client{http: &http.Client{
		Transport: transport, Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type ClientError struct {
	Status int
	Code   string
}

func (e *ClientError) Error() string {
	return fmt.Sprintf("compose updater returned HTTP %d (%s)", e.Status, e.Code)
}

func (c *Client) Check(ctx context.Context, version string, force bool) (Check, error) {
	var result Check
	path := "/check?status_schema=3&release_links=true&version=" + url.QueryEscape(version)
	if force {
		path += "&force=true"
	}
	checkClient := *c.http
	checkClient.Timeout = discoveryTimeout + 2*time.Second
	err := (&Client{http: &checkClient}).request(ctx, http.MethodGet, path, nil, &result)
	return result, err
}

func (c *Client) Events(ctx context.Context) ([]Event, error) {
	var result []Event
	err := c.request(ctx, http.MethodGet, "/events", nil, &result)
	return result, err
}

func (c *Client) DispatchUpstream(ctx context.Context) error {
	client := *c.http
	client.Timeout = 10 * time.Second
	return (&Client{http: &client}).request(ctx, http.MethodPost, "/upstream-sync", nil, &struct{}{})
}

func (c *Client) Start(ctx context.Context, input StartRequest) (Operation, error) {
	var result Operation
	err := c.request(ctx, http.MethodPost, "/update", &input, &result)
	return result, err
}

func (c *Client) Status(ctx context.Context, id string) (Operation, error) {
	var result Operation
	err := c.request(ctx, http.MethodGet, "/operations/"+url.PathEscape(id), nil, &result)
	return result, err
}

func (c *Client) request(ctx context.Context, method, path string, body *StartRequest, out any) error {
	var reqBody []byte
	if body != nil {
		reqBody, _ = json.Marshal(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://updater"+path, bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiError struct {
			Code string `json:"code"`
		}
		_ = DecodeJSON(resp.Body, &apiError)
		return &ClientError{Status: resp.StatusCode, Code: apiError.Code}
	}
	return DecodeJSON(resp.Body, out)
}
