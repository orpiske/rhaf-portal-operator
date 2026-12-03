// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	ctrl "sigs.k8s.io/controller-runtime"
)

// log is the debug-level logger for the rhaf package. It does not come from the
// reconcile context, so its entries do not repeat the controller, object, and
// reconcile ID values.
var logger = ctrl.Log.WithName("rhaf").V(1)
