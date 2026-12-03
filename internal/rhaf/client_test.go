// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const activeForward = `{
  "data": {
    "name": "kafka-dev-mcp",
    "address": "http://kafka-mcp.kafka-dev.svc:8080/mcp",
    "namespaceBase": "kafka-dev",
    "conventionalNamespace": "kafka-dev-all",
    "progressiveNamespace": "kafka-dev-progressive",
    "labels": {"rhaf.portal/product-id":"kafka","rhaf.internal/example":"runtime"},
    "credentialBindings": {"discovery":"kafka-token","invocation":null},
    "registrationId": "registration-123",
    "state": "active",
    "available": null,
    "message": null
  },
  "error": null
}`

type handlerTransport http.HandlerFunc

func (handle handlerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil {
		defer func() { _ = request.Body.Close() }()
	}
	response := httptest.NewRecorder()
	handle(response, request)

	return response.Result(), nil
}

func TestGetRequiresContractResponse(t *testing.T) {
	for _, tc := range []struct {
		name             string
		status           int
		body             string
		collectionStatus int
		collectionBody   string
		wantForward      bool
		wantError        bool
	}{
		{name: "active with unknown availability", status: http.StatusOK, body: activeForward, wantForward: true},
		{
			name: "confirmed missing", status: http.StatusNotFound, body: `{"data":null,"error":"Registration not found"}`,
			collectionStatus: http.StatusOK, collectionBody: `{"data":[],"error":null}`,
		},
		{
			name: "live Core fallback", status: http.StatusNotFound, body: `{"data":null,"error":"Not Found"}`,
			collectionStatus: http.StatusNotFound, collectionBody: `{"data":null,"error":"Not Found"}`, wantError: true,
		},
		{
			name: "collection disagrees", status: http.StatusNotFound, body: `{"data":null,"error":"Registration not found"}`,
			collectionStatus: http.StatusOK, collectionBody: `{"data":[{"name":"kafka-dev-mcp"}],"error":null}`, wantError: true,
		},
		{name: "route not installed", status: http.StatusNotFound, body: "404 page not found", wantError: true},
		{name: "invalid missing envelope", status: http.StatusNotFound, body: `{"error":"Registration not found"}`, wantError: true},
		{name: "redirect", status: http.StatusFound, wantError: true},
		{name: "wrong name", status: http.StatusOK, body: strings.Replace(activeForward, "kafka-dev-mcp", "other-mcp", 1), wantError: true},
		{name: "missing bindings", status: http.StatusOK, body: strings.Replace(activeForward, `"credentialBindings"`, `"wrongField"`, 1), wantError: true},
		{name: "oversize response", status: http.StatusOK, body: activeForward + strings.Repeat(" ", maxResponseSize), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collectionRead := false
			transport := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/rhaf/v1/forwards" {
					if collectionRead || tc.collectionStatus == 0 {
						t.Fatalf("unexpected collection read")
					}
					collectionRead = true
					w.WriteHeader(tc.collectionStatus)
					_, _ = io.WriteString(w, tc.collectionBody)
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/api/rhaf/v1/forwards/kafka-dev-mcp" || r.Header.Get("Accept") != "application/json" {
					t.Errorf("unexpected GET request: %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})

			client := New("http://core.example.test", &http.Client{Transport: transport})
			forward, err := client.Get(t.Context(), "kafka-dev-mcp")
			if collectionRead != (tc.collectionStatus != 0) {
				t.Fatalf("collection read = %t, want %t", collectionRead, tc.collectionStatus != 0)
			}
			if (err != nil) != tc.wantError || (forward != nil) != tc.wantForward {
				t.Fatalf("Get = (%+v, %v), want forward = %v, error = %v", forward, err, tc.wantForward, tc.wantError)
			}
			if forward != nil && (forward.RegistrationID != "registration-123" || forward.State != StateActive ||
				forward.CredentialBindings != (CredentialBindings{Discovery: "kafka-token"})) {
				t.Fatalf("unexpected decoded forward: %+v", forward)
			}
		})
	}
}

func TestWriteUsesContractAndChecksResult(t *testing.T) {
	desired := ForwardRequest{
		Name: "kafka-dev-mcp", Address: "http://kafka-mcp.kafka-dev.svc:8080/mcp", NamespaceBase: "kafka-dev",
		Labels: map[string]string{"rhaf.portal/product-id": "kafka"}, CredentialBindings: CredentialBindings{Discovery: "kafka-token"},
	}
	for _, tc := range []struct {
		name       string
		method     string
		path       string
		status     int
		body       string
		wantStatus int
		wantError  bool
	}{
		{
			name: "create", method: http.MethodPost, path: "/api/rhaf/v1/forwards", status: http.StatusCreated, body: activeForward,
		},
		{
			name: "replace", method: http.MethodPut, path: "/api/rhaf/v1/forwards/kafka-dev-mcp", status: http.StatusOK, body: activeForward,
		},
		{
			name: "unexpected configuration", method: http.MethodPut, path: "/api/rhaf/v1/forwards/kafka-dev-mcp", status: http.StatusOK,
			body: strings.Replace(activeForward, "kafka-token", "other-token", 1), wantError: true,
		},
		{
			name: "pending cleanup", method: http.MethodPost, path: "/api/rhaf/v1/forwards", status: http.StatusAccepted,
			body: strings.Replace(activeForward, `"active"`, `"failedRegistrationCleanup"`, 1), wantStatus: http.StatusAccepted, wantError: true,
		},
		{
			name: "redirect", method: http.MethodPost, path: "/api/rhaf/v1/forwards", status: http.StatusTemporaryRedirect,
			wantStatus: http.StatusTemporaryRedirect, wantError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != tc.path || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("unexpected write request: %s %s", r.Method, r.URL.Path)
				}
				wantBody := map[string]any{
					"name": "kafka-dev-mcp", "address": "http://kafka-mcp.kafka-dev.svc:8080/mcp", "namespaceBase": "kafka-dev",
					"labels": map[string]any{"rhaf.portal/product-id": "kafka"}, "credentialBindings": map[string]any{"discovery": "kafka-token"},
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, wantBody) {
					t.Errorf("write body = %v, want %v, decode error = %v", body, wantBody, err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})

			client := New("http://core.example.test", &http.Client{Transport: transport})
			write := client.Create
			if tc.method == http.MethodPut {
				write = client.Replace
			}
			err := write(t.Context(), desired)
			if (err != nil) != tc.wantError {
				t.Fatalf("write returned %v, want error = %v", err, tc.wantError)
			}
			var statusError *StatusError
			if tc.wantStatus != 0 && (!errors.As(err, &statusError) || statusError.Code != tc.wantStatus) {
				t.Fatalf("write returned %v, want status error %d", err, tc.wantStatus)
			}
		})
	}
}
