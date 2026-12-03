// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
)

const (
	operatorLabelPrefix = "rhaf.operator/"
	coreLabelPrefix     = "rhaf.internal/"
)

const (
	reasonRegistered             = "Registered"
	reasonCoreUnavailable        = "CoreUnavailable"
	reasonInvalidDeclaration     = "InvalidDeclaration"
	reasonImmutableNamespaceBase = "ImmutableNamespaceBase"
	reasonRegistrationPending    = "RegistrationPending"
	reasonRegistrationConflict   = "RegistrationConflict"
	reasonRegistrationRejected   = "RegistrationRejected"
	reasonRegistrationFailed     = "RegistrationFailed"
	reasonReplacementFailed      = "ReplacementFailed"
)

func desiredForward(server *rhafv1alpha1.RHAFMCPServer, core *rhafv1alpha1.RHAFPortalCore) (rhaf.ForwardRequest, error) {
	labels := map[string]string{
		operatorLabelPrefix + "core-uid":         string(core.UID),
		operatorLabelPrefix + "source-uid":       string(server.UID),
		operatorLabelPrefix + "source-kind":      "RHAFMCPServer",
		operatorLabelPrefix + "source-namespace": server.Namespace,
		operatorLabelPrefix + "source-name":      server.Name,
		operatorLabelPrefix + "strategy":         "explicit",
	}
	for key, value := range server.Spec.Labels {
		if strings.HasPrefix(key, operatorLabelPrefix) || strings.HasPrefix(key, coreLabelPrefix) {
			return rhaf.ForwardRequest{}, errors.New("spec.labels includes a reserved label prefix")
		}
		labels[key] = value
	}
	bindings, err := forwardBindings(server.Spec)
	if err != nil {
		return rhaf.ForwardRequest{}, err
	}

	return rhaf.ForwardRequest{
		Name: server.Name, Address: server.Spec.Address, NamespaceBase: server.Spec.NamespaceBase,
		Labels: labels, CredentialBindings: bindings,
	}, nil
}

func forwardBindings(spec rhafv1alpha1.RHAFMCPServerSpec) (rhaf.CredentialBindings, error) {
	bindings := rhaf.CredentialBindings{
		Discovery: spec.DiscoveryCredentialBindingID, Invocation: spec.InvocationCredentialBindingID,
	}
	if spec.CredentialBindings == nil {
		return bindings, nil
	}

	nested := spec.CredentialBindings
	if nested.Discovery != "" && bindings.Discovery != "" && nested.Discovery != bindings.Discovery ||
		nested.Invocation != "" && bindings.Invocation != "" && nested.Invocation != bindings.Invocation {
		return rhaf.CredentialBindings{}, errors.New("nested and flat credential binding references disagree")
	}
	if nested.Discovery != "" {
		bindings.Discovery = nested.Discovery
	}
	if nested.Invocation != "" {
		bindings.Invocation = nested.Invocation
	}

	return bindings, nil
}

// forwardBlock prevents writes while an existing registration is pending or
// incompatible with this declaration.
func forwardBlock(current *rhaf.Forward, desired rhaf.ForwardRequest) (string, string, error) {
	if current.State != rhaf.StateActive {
		return reasonRegistrationPending, "Core has not completed lifecycle work for the forward",
			errors.New("core forward lifecycle operation is pending")
	}
	if current.NamespaceBase != desired.NamespaceBase {
		return reasonImmutableNamespaceBase, "The existing Core forward has a different immutable namespace base", nil
	}

	return "", "", nil
}

func reconcileForward(ctx context.Context, coreClient *rhaf.Client, desired rhaf.ForwardRequest) (string, string, error) {
	current, err := coreClient.Get(ctx, desired.Name)
	if err != nil {
		return reasonRegistrationFailed, "Could not read the Core forward", err
	}

	if current != nil {
		if reason, message, err := forwardBlock(current, desired); reason != "" {
			return reason, message, err
		}
		if desired.Matches(current) {
			return reasonRegistered, "Core has the declared forward configuration", nil
		}

		err = coreClient.Replace(ctx, desired)
	} else {
		err = coreClient.Create(ctx, desired)
	}
	if err == nil {
		return reasonRegistered, "Core has the declared forward configuration", nil
	}

	return observeForwardAfterWrite(ctx, coreClient, desired, current != nil, err)
}

func observeForwardAfterWrite(ctx context.Context, coreClient *rhaf.Client, desired rhaf.ForwardRequest, replacing bool, writeErr error) (string, string, error) {
	// Do not make another write here. Every retry starts with a new read.
	current, readErr := coreClient.Get(ctx, desired.Name)
	if readErr != nil {
		return reasonRegistrationFailed, "Could not verify the Core forward after a write", errors.Join(writeErr, readErr)
	}
	if current != nil {
		if reason, message, err := forwardBlock(current, desired); reason != "" {
			return reason, message, err
		}
		if desired.Matches(current) {
			return reasonRegistered, "Core has the declared forward configuration", nil
		}
	}

	if statusErr, ok := errors.AsType[*rhaf.StatusError](writeErr); ok {
		switch statusErr.Code {
		case http.StatusConflict:
			return reasonRegistrationConflict, "Core reported a forward or namespace conflict", writeErr
		case http.StatusAccepted:
			return reasonRegistrationPending, "Core accepted the request and is completing lifecycle work", writeErr
		case http.StatusBadRequest:
			return reasonRegistrationRejected, "Core rejected the forward configuration", writeErr
		}
	}
	if replacing {
		return reasonReplacementFailed, "Could not verify that Core replaced the existing forward", writeErr
	}

	return reasonRegistrationFailed, "Could not verify that Core created the forward", writeErr
}
