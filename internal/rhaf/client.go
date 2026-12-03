// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

// Package rhaf implements the Core forward lifecycle HTTP contract from
// rhaf-api/openapi.json at revision 05ba96e38b7873af60ded48584f2bcecfeb750dd.
package rhaf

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
	forwardsPath        = "/api/rhaf/v1/forwards"
	requestTimeout      = 30 * time.Second
	maxResponseSize     = 1 << 20
	internalLabelPrefix = "rhaf.internal/"
	jsonMediaType       = "application/json"
)

// Forward states from the Core lifecycle contract.
const (
	StateRegistering               = "registering"
	StateActive                    = "active"
	StateFailedRegistrationCleanup = "failedRegistrationCleanup"
	StateDeleting                  = "deleting"
	StateDeleted                   = "deleted"
)

// CredentialBindings references bindings already loaded by Core.
type CredentialBindings struct {
	Discovery  string `json:"discovery,omitempty"`
	Invocation string `json:"invocation,omitempty"`
}

// ForwardRequest describes the desired configuration of one named forward.
type ForwardRequest struct {
	Name               string             `json:"name"`
	Address            string             `json:"address"`
	NamespaceBase      string             `json:"namespaceBase"`
	Labels             map[string]string  `json:"labels,omitempty"`
	CredentialBindings CredentialBindings `json:"credentialBindings,omitzero"`
}

// Forward contains the configuration, opaque identity, and lifecycle state read
// from Core. Availability, presentation details, and diagnostics do not affect
// configuration comparison.
type Forward struct {
	ForwardRequest

	RegistrationID string `json:"registrationId"`
	State          string `json:"state"`
}

// Matches reports whether the stored desired configuration equals this request.
func (request ForwardRequest) Matches(current *Forward) bool {
	if request.Name != current.Name || request.Address != current.Address || request.NamespaceBase != current.NamespaceBase ||
		request.CredentialBindings != current.CredentialBindings {
		return false
	}

	for key, want := range request.Labels {
		if got, ok := current.Labels[key]; !ok || got != want {
			return false
		}
	}
	for key := range current.Labels {
		if _, ok := request.Labels[key]; !ok && !strings.HasPrefix(key, internalLabelPrefix) {
			return false
		}
	}

	return true
}

// StatusError reports a status outside the expected lifecycle response.
// Core response bodies are excluded from error messages.
type StatusError struct {
	Method string
	Code   int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("Core lifecycle %s returned HTTP %d", e.Method, e.Code)
}

// Client sends requests to the RHAF Core management listener.
type Client struct {
	collection string
	httpClient http.Client
}

// New creates a client for a Core management base URL. Pass nil to use the
// standard HTTP transport. The client does not follow redirects.
func New(baseURL string, httpClient *http.Client) *Client {
	var boundedClient http.Client
	if httpClient != nil {
		boundedClient = *httpClient
	}
	if boundedClient.Timeout <= 0 || boundedClient.Timeout > requestTimeout {
		boundedClient.Timeout = requestTimeout
	}
	boundedClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return &Client{
		collection: strings.TrimRight(baseURL, "/") + forwardsPath,
		httpClient: boundedClient,
	}
}

// Get reads a forward by name. A nil result and nil error mean confirmed absence.
func (c *Client) Get(ctx context.Context, name string) (*Forward, error) {
	endpoint := c.itemURL(name)
	logger.Info(">>>>> Forward GET")

	current, err := c.request(ctx, http.MethodGet, endpoint, name, http.StatusOK, nil)
	if err != nil {
		logger.Info("Core forward read failed", "reason", err.Error())

		return nil, err
	}
	if current != nil {
		logger.Info("Core forward read", forwardLogValues(current)...)

		return current, nil
	}

	// Core's fallback route can return the same JSON envelope as an item 404.
	// Verify that the lifecycle collection exists and agrees before allowing a create.
	logger.Info("Core forward item not found; verifying absence in the collection")
	if err := c.verifyAbsence(ctx, name); err != nil {
		logger.Info("Core forward absence not confirmed", "reason", err.Error())

		return nil, err
	}
	logger.Info("Core forward absence confirmed")

	return nil, nil
}

// forwardLogValues returns the fields of a forward that are safe to log.
// Credential bindings are references to bindings loaded by Core, not secrets.
func forwardLogValues(forward *Forward) []any {
	return []any{
		"registrationId", forward.RegistrationID,
		"state", forward.State,
		"address", forward.Address,
		"namespaceBase", forward.NamespaceBase,
		"labels", forward.Labels,
		"discoveryBinding", forward.CredentialBindings.Discovery,
		"invocationBinding", forward.CredentialBindings.Invocation,
	}
}

// Create registers a new forward. A 202 cleanup response is returned as an error.
func (c *Client) Create(ctx context.Context, desired ForwardRequest) error {
	return c.write(ctx, http.MethodPost, c.collection, http.StatusCreated, desired)
}

// Replace applies desired configuration to an existing forward.
func (c *Client) Replace(ctx context.Context, desired ForwardRequest) error {
	return c.write(ctx, http.MethodPut, c.itemURL(desired.Name), http.StatusOK, desired)
}

func (c *Client) itemURL(name string) string {
	return c.collection + "/" + url.PathEscape(name)
}

func (c *Client) write(ctx context.Context, method, endpoint string, status int, desired ForwardRequest) error {
	body, err := json.Marshal(desired)
	if err != nil {
		return fmt.Errorf("encode Core lifecycle %s request: %w", method, err)
	}
	current, err := c.request(ctx, method, endpoint, desired.Name, status, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if current.State != StateActive || !desired.Matches(current) {
		return fmt.Errorf("core lifecycle %s response did not confirm the desired active registration", method)
	}

	return nil
}

type forwardEnvelope struct {
	Data  json.RawMessage `json:"data"`
	Error json.RawMessage `json:"error"`
}

func (c *Client) do(ctx context.Context, method, endpoint string, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("build Core lifecycle %s request", method)
	}
	request.Header.Set("Accept", jsonMediaType)
	if body != nil {
		request.Header.Set("Content-Type", jsonMediaType)
		// Leave retries of writes to the reconciler, after it reads Core state.
		request.GetBody = nil
	}

	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("core lifecycle %s request failed", method)
	}

	return response, nil
}

func (c *Client) request(ctx context.Context, method, endpoint, name string, status int, body io.Reader) (*Forward, error) {
	logger.Info("request", "expectedStatusCode", status, "endpoint", endpoint)

	response, err := c.do(ctx, method, endpoint, body)
	if err != nil {
		logger.Info("Core lifecycle request failed", "reason", err.Error())

		return nil, err
	}
	defer func() { _ = response.Body.Close() }()

	logger.Info("forward response received", "statusCode", response.StatusCode, "expectedStatusCode", status)
	if response.StatusCode != status {
		if method == http.MethodGet && response.StatusCode == http.StatusNotFound && isMissingEnvelope(response.Body) {
			logger.Info("Core lifecycle response reports a missing forward")

			return nil, nil
		}

		return nil, &StatusError{Method: method, Code: response.StatusCode}
	}

	forward, err := readForward(response.Body, name)
	if err != nil {
		logger.Info("  response has invalid forward data", "reason", err.Error())

		return nil, fmt.Errorf("invalid Core lifecycle %s response: %w", method, err)
	}
	logger.Info("response forward read", forwardLogValues(forward)...)

	return forward, nil
}

func (c *Client) verifyAbsence(ctx context.Context, name string) error {
	logger.Info(" ===  verify absence")

	response, err := c.do(ctx, http.MethodGet, c.collection, nil)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()

	logger.Info("    collection responded", "statusCode", response.StatusCode)
	if response.StatusCode != http.StatusOK {
		return &StatusError{Method: http.MethodGet, Code: response.StatusCode}
	}

	envelope, err := readEnvelope(response.Body)
	if err != nil {
		return err
	}
	var entries []struct {
		Name string `json:"name"`
	}
	if string(envelope.Error) != "null" || json.Unmarshal(envelope.Data, &entries) != nil || entries == nil {
		return errors.New("invalid core lifecycle collection response")
	}
	logger.Info("Core forward collection read", "count", len(entries))
	for i, entry := range entries {
		if entry.Name == "" {
			logger.Info("Core forward collection entry has no name", "index", i)

			return errors.New("core lifecycle collection returned a forward without a name")
		}
		if entry.Name == name {
			logger.Info("Core forward collection contains the forward that the item read did not find", "index", i)

			return errors.New("core lifecycle item and collection reads disagree")
		}
	}

	return nil
}

func isMissingEnvelope(body io.Reader) bool {
	envelope, err := readEnvelope(body)
	if err != nil || string(envelope.Data) != "null" {
		return false
	}

	var message string

	return json.Unmarshal(envelope.Error, &message) == nil && message != ""
}

func readForward(body io.Reader, name string) (*Forward, error) {
	envelope, err := readEnvelope(body)
	if err != nil {
		return nil, err
	}
	var data struct {
		Forward

		Bindings *CredentialBindings `json:"credentialBindings"`
	}
	if string(envelope.Error) != "null" || json.Unmarshal(envelope.Data, &data) != nil ||
		data.Name != name || data.Address == "" || data.NamespaceBase == "" || data.RegistrationID == "" ||
		data.Labels == nil || data.Bindings == nil {
		return nil, errors.New("invalid forward data")
	}

	switch data.State {
	case StateRegistering, StateActive, StateFailedRegistrationCleanup, StateDeleting, StateDeleted:
		data.CredentialBindings = *data.Bindings

		return &data.Forward, nil
	default:
		return nil, errors.New("invalid forward state")
	}
}

func readEnvelope(body io.Reader) (forwardEnvelope, error) {
	var envelope forwardEnvelope
	data, err := io.ReadAll(io.LimitReader(body, maxResponseSize+1))
	if err != nil {
		logger.Info("Cannot read forward response body", "reason", err.Error(), "bytesRead", len(data))

		return envelope, errors.New("cannot read lifecycle response body")
	}
	if len(data) > maxResponseSize {
		logger.Info("forward response body exceeds the size limit", "limitBytes", maxResponseSize)

		return envelope, errors.New("cannot read lifecycle response body")
	}
	if json.Unmarshal(data, &envelope) != nil {
		logger.Info("forward response body is not a JSON envelope", "bytes", len(data))

		return envelope, errors.New("invalid lifecycle response envelope")
	}
	logEnvelope(envelope, len(data))

	return envelope, nil
}

// logEnvelope logs the envelope shape and the Core error message. The data
// payload is not logged because it can contain fields outside this contract.
func logEnvelope(envelope forwardEnvelope, size int) {
	values := []any{
		"bytes", size,
		"hasData", len(envelope.Data) > 0 && string(envelope.Data) != "null",
		"hasError", len(envelope.Error) > 0 && string(envelope.Error) != "null",
	}
	var message string
	if json.Unmarshal(envelope.Error, &message) == nil && message != "" {
		values = append(values, "coreError", message)
	}
	logger.Info("  forward response envelope read", values...)
}
