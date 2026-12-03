// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func logWorkloadChange(ctx context.Context, kind, name string, operation controllerutil.OperationResult) {
	if operation != controllerutil.OperationResultNone {
		ctrl.LoggerFrom(ctx).V(1).Info("Core workload changed", "kind", kind, "resourceName", name, "operation", operation)
	}
}

// Compare the persisted conditions so a retry or an observed-generation update
// alone does not report the same failure again.
func logConditionChanges(ctx context.Context, before, after []metav1.Condition, cause error) {
	logger := ctrl.LoggerFrom(ctx)
	for _, condition := range after {
		previous := meta.FindStatusCondition(before, condition.Type)
		if previous != nil && previous.Status == condition.Status && previous.Reason == condition.Reason && previous.Message == condition.Message {
			continue
		}
		entry := logger.WithValues("condition", condition.Type, "status", condition.Status,
			"reason", condition.Reason, "observedGeneration", condition.ObservedGeneration)
		if previous != nil {
			entry = entry.WithValues("previousStatus", previous.Status, "previousReason", previous.Reason)
		}
		if err := conditionError(condition, cause); err != nil {
			entry.Error(err, "Condition changed")

			continue
		}
		entry.V(1).Info("Condition changed", "detail", condition.Message)
	}
	for _, previous := range before {
		if meta.FindStatusCondition(after, previous.Type) == nil {
			logger.V(1).Info("Condition removed", "condition", previous.Type, "previousStatus", previous.Status, "previousReason", previous.Reason)
		}
	}
}

func conditionError(condition metav1.Condition, cause error) error {
	if condition.Status != metav1.ConditionFalse {
		return nil
	}
	if cause != nil {
		return cause
	}
	switch condition.Reason {
	case reasonUnavailable, reasonNotDeployed, reasonPreviousInstallationCleanup, reasonCoreUnavailable, "Disabled":
		return nil
	default:
		return errors.New(condition.Message)
	}
}
