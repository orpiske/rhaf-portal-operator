// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"maps"

	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const finalizerName = "rhaf.ai.redhat.com/finalizer"

// reconcileResourceMetadata applies common labels and the finalizer in a single update.
func reconcileResourceMetadata(ctx context.Context, kubeClient client.Client, object client.Object) error {
	if !object.GetDeletionTimestamp().IsZero() {
		if controllerutil.RemoveFinalizer(object, finalizerName) {
			return kubeClient.Update(ctx, object)
		}

		return nil
	}

	desired := labels.Merge(object.GetLabels(), OperatorLabels())
	addedFinalizer := controllerutil.AddFinalizer(object, finalizerName)
	if !addedFinalizer && maps.Equal(object.GetLabels(), desired) {
		return nil
	}
	object.SetLabels(desired)

	return kubeClient.Update(ctx, object)
}
