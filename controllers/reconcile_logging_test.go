// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"testing"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type logEntry struct {
	Level, Msg, Kind, Operation, Condition, Reason, Error string
}

func readEntries(t *testing.T, buf *bytes.Buffer) []logEntry {
	t.Helper()
	var entries []logEntry
	decoder := json.NewDecoder(buf)
	for {
		var entry logEntry
		err := decoder.Decode(&entry)
		if errors.Is(err, io.EOF) {
			return entries
		}
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
}

func TestCoreReconcileLogs(t *testing.T) {
	var buf bytes.Buffer
	ctx := ctrl.LoggerInto(t.Context(), zap.New(zap.WriteTo(&buf), zap.UseDevMode(true), zap.JSONEncoder()))
	core := testCore()
	core.Spec.WanakuConfig = &rhafv1alpha1.RHAFPortalCoreWanakuConfigSpec{
		ConfigMapRef: rhafv1alpha1.ConfigMapKeyReference{Name: "missing", Key: "config"},
	}
	r, kube := newCoreReconciler(t, core)
	reconcile := func() []logEntry {
		t.Helper()
		if _, err := r.Reconcile(ctx, requestFor(core)); err != nil {
			t.Fatal(err)
		}
		return readEntries(t, &buf)
	}
	var failures []logEntry
	for _, entry := range reconcile() {
		if entry.Level == "error" {
			failures = append(failures, entry)
		}
	}
	if len(failures) != 1 || failures[0].Reason != reasonConfigMapNotFound || failures[0].Error != `ConfigMap "missing" does not exist` {
		t.Fatalf("unexpected condition errors: %+v", failures)
	}
	core = getCore(t, kube, core.Name)
	core.Generation++
	if err := kube.Update(ctx, core); err != nil {
		t.Fatal(err)
	}
	for _, entry := range reconcile() {
		if entry.Condition != "" || entry.Level == "error" {
			t.Fatalf("generation-only change repeated condition: %+v", entry)
		}
	}
	if err := kube.Create(ctx, &corev1.ConfigMap{Name: "missing", Namespace: "test", Data: map[string]string{"config": "value"}}); err != nil {
		t.Fatal(err)
	}
	created, recovered := false, false
	for _, entry := range reconcile() {
		if entry.Level == "debug" && entry.Kind == "Deployment" && entry.Operation == "created" {
			created = true
		}
		if entry.Level == "debug" && entry.Condition == rhafv1alpha1.ConditionConfigValid && entry.Reason == reasonValid {
			recovered = true
		}
	}
	if !created || !recovered {
		t.Fatalf("deployment creation logged = %t, recovery logged = %t", created, recovered)
	}
	core = getCore(t, kube, core.Name)
	core.Spec.Image += "-updated"
	if err := kube.Update(ctx, core); err != nil {
		t.Fatal(err)
	}
	for _, entry := range reconcile() {
		if entry.Level == "debug" && entry.Kind == "Deployment" && entry.Operation == "updated" {
			return
		}
	}
	t.Fatal("missing Deployment update log")
}

func TestRegistrationConditionLogs(t *testing.T) {
	var buf bytes.Buffer
	ctx := ctrl.LoggerInto(t.Context(), zap.New(zap.WriteTo(&buf), zap.UseDevMode(true), zap.JSONEncoder()))
	waiting := []metav1.Condition{{Type: rhafv1alpha1.ConditionRegistered, Status: metav1.ConditionFalse, Reason: reasonCoreUnavailable, Message: "Waiting for Core"}}
	failed := []metav1.Condition{{Type: rhafv1alpha1.ConditionRegistered, Status: metav1.ConditionFalse, Reason: reasonCoreUnavailable, Message: "Could not resolve Core"}}
	logConditionChanges(ctx, nil, waiting, nil)
	logConditionChanges(ctx, waiting, failed, errors.New("service read failed"))
	logConditionChanges(ctx, failed, failed, errors.New("service read failed"))
	entries := readEntries(t, &buf)
	if len(entries) != 2 || entries[0].Level != "debug" || entries[1].Level != "error" || entries[1].Error != "service read failed" {
		t.Fatalf("unexpected registration logs: %+v", entries)
	}
}
