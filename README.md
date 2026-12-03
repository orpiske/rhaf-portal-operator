# RHAF Portal Operator

RHAF Portal Operator manages [RHAF Portal Core](https://github.com/rhaf-ai/rhaf-portal-core)
in Kubernetes. The rhaf-portal-operator and rhaf-portal-core are deployed to a single namespace,
while the RHAFMCPServer can be deployed to any namespace.

RHAF Portal Core is shortened to `Core`.

This repository owns the Go operator and its container image. RHAF Portal Core owns the Rust
runtime. The UI and shared test infrastructure belong in separate repositories.

## Build

Install Make and the Go version specified in `go.mod`.

```bash
make build
make test
make fmt-check
make check
```

`make build` writes `build/rhaf-portal-operator`. `make test` runs Go tests and
`go vet`. To check against a running Core, see [Verify the lifecycle API](#verify-the-lifecycle-api).

Generate the API artifacts after changing API files or types:

```bash
make generate
make manifests
```

Generated CRDs are stored in `config/crd/bases`. Both resources are in
`rhaf.ai.redhat.com/v1alpha1` and provide a `status` subresource.
`RHAFPortalCore` is cluster-scoped.

The linter enables all linters with explicit exclusions in `.golangci.yml`.
`make check` runs the linter and `govulncheck`. `make fmt` applies gofmt and
goimports formatting. Quality targets install pinned tools in the ignored
`bin/` directory on first use. They require network access.

## Install RHAF Portal Core

Install one operator per cluster. The namespace contains
the operator and the Core workload.
The chart grants the operator cluster-wide access to the RHAF APIs and limits
workload permissions to the release namespace. The operator creates its
`rhaf-portal-operator` leader election Lease and records leadership Events in
its pod namespace. Give permission to create or modify `RHAFPortalCore` only
to trusted administrators because it specifies the Core image.

The chart requires Kubernetes 1.30 or later and supports OpenShift 4.22 or
later. A fixed `ClusterRoleBinding` reserves the
operator Deployment name and release namespace in its immutable role reference.
A validating admission policy uses that reservation to reject a second Deployment
labeled `app.kubernetes.io/name=rhaf-portal-operator`, including copies submitted
directly to the Kubernetes API. The installer needs permission to create the
admission policy and binding. On first install it also needs to list Deployments
across namespaces so the chart can detect an operator from an earlier release.

Install the operator in a new cluster with Helm. Set the image to a
cluster-scoped operator build that your cluster can pull:

```bash
helm install rhaf-portal-operator charts/rhaf-portal-operator \
  --namespace rhaf-system --create-namespace \
  --set-string image=REGISTRY/REPOSITORY:TAG
```

This release supports fresh installations only. Before reinstalling, remove the
previous operator release (including any custom-named Deployment) and prune
its resources and RHAF CRDs. Deleting a CRD also deletes its custom resources.
In-place upgrades and migration of existing resources are outside the supported
installation workflow.

To use a Wanaku bootstrap configuration, create the ConfigMap in the release
namespace:

```bash
kubectl create configmap wanaku --namespace rhaf-system --from-file=wanaku.yaml=/path/to/wanaku.yaml
```

Create a cluster-scoped `RHAFPortalCore` with any valid Kubernetes name. Omit
`metadata.namespace`. The operator uses its pod namespace for the Core
workload. These examples use `rhaf-system`.

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFPortalCore
metadata:
  name: core
spec:
  image: quay.io/rhaf-ai/rhaf-portal-core:latest
  storage:
    size: 100Mi          # default
  management:
    port: 8080           # default
    ingress:
      enabled: true      # access from outside cluster
      hosts:
        - rhaf-mgmt.192.168.39.162.nip.io
  mcp:
    port: 8081           # default
    ingress:
      hosts:
        - rhaf-mcp.192.168.39.162.nip.io
  wanakuConfig:          # optional
    configMapRef:
      name: wanaku
      key: wanaku.yaml
```

The operator creates these resources in its own namespace:

| Resource | Name | Purpose |
|----------|------|---------|
| Deployment | `rhaf-core` | One Core replica with the `Recreate` strategy. |
| PersistentVolumeClaim | `rhaf-core-data` | Core data at `/var/lib/rhaf-portal`. |
| Service | `rhaf-core-management` | Port `management`. |
| Service | `rhaf-core-mcp` | Port `mcp`. |

Helm installs the operator Deployment, its pod template, and chart resources with
`app.kubernetes.io/managed-by=Helm` and `app.kubernetes.io/part-of=rhaf-portal`.
The operator labels each `RHAFPortalCore` and `RHAFMCPServer` instance during
reconciliation. These custom resources, the Core Deployment, pods, Services,
Ingresses, data PVC, and operator leader election Lease carry `app.kubernetes.io/managed-by=rhaf-portal-operator` and
`app.kubernetes.io/part-of=rhaf-portal`.

Core listens on `0.0.0.0` at the configured ports. The management and MCP ports
must be different. The probes use `GET /healthz` on the management port. The
operator exposes both Services through HTTPS ingress by default.

### Portal Core ingress

Configure ingress independently under `spec.mcp.ingress` and
`spec.management.ingress`. Both default to enabled. MCP routes to the
`rhaf-core-mcp` Service and management routes to `rhaf-core-management`.
The management API has no caller authentication. Set
`spec.management.ingress.enabled: false` to keep it internal.

Specify an `ingress` block for each listener. Each enabled Ingress requires at
least one DNS name in `hosts`. Use distinct hosts for the two Services on the
same ingress class. On Minikube, point those names at the ingress address. On
OpenShift, choose names under the cluster ingress domain to use its default
wildcard certificate.

Each Ingress uses its Service's named port. Omit `className` to use the cluster
default and omit `tls` to use the ingress controller's default certificate.

To override the certificate, create a `kubernetes.io/tls` Secret in the Core
workload namespace and set its matching hosts:

```yaml
spec:
  mcp:
    ingress:
      hosts:
        - mcp.example.com
      tls:
        secretName: rhaf-mcp-tls
  management:
    ingress:
      enabled: false
```

Set either Ingress's `enabled` field to `false` to remove that Ingress. Check
`IngressConfigured` for MCP and `ManagementIngressConfigured` for management.

Core runs as a non-root user. The pod uses a `RuntimeDefault` seccomp profile,
a read-only root filesystem, no Linux capabilities, no privilege escalation, and
no service account token. The CRD rejects `runAsNonRoot: false` and
`runAsUser: 0`. Set `spec.podSecurityContext` to add pod settings. On OpenShift,
leave it empty: the restricted SCC assigns the UID and `fsGroup`. On other
clusters, set `fsGroup` so Core can write to the data volume:

```yaml
spec:
  podSecurityContext:
    fsGroup: 1001
```

Any pod that can reach the `rhaf-core-management` Service can use the management
API. Restrict access with a NetworkPolicy if other workloads share the namespace
or cluster network.

`spec.wanakuConfig` mounts one ConfigMap key read-only and passes it to Core
with `--wanaku-config`. A change to the key content restarts Core. If the
ConfigMap or key does not exist, the operator does not create or update the
Deployment and sets `ConfigValid` to `False`.

Set `spec.env`, `spec.podLabels`, and `spec.podAnnotations` to configure the Core
pod:

```yaml
spec:
  image: quay.io/rhaf-ai/rhaf-portal-core:latest
  env:
    - name: RUST_LOG
      value: info
    - name: KAFKA_TOKEN
      valueFrom:
        secretKeyRef:
          name: kafka-mcp
          key: token
  podLabels:
    team.example.com/owner: platform
  podAnnotations:
    team.example.com/runbook: https://example.com/runbooks/rhaf
```

List environment variables in the order that Kubernetes should expand them.
Use `valueFrom` to reference a Secret or ConfigMap in the Core workload
namespace. Edit or remove these fields through the custom resource to roll out
the updated Core pod. Operator-managed labels, including the Service selector
labels, take precedence. Kubernetes manages `pod-template-hash`, and the
operator manages `rhaf.ai.redhat.com/wanaku-config-hash`.

Only one Core installation can run in the cluster. The current workload owner
stays active. If no installation owns the workload, the oldest Core resource
takes precedence, with the name breaking ties. Other Core resources report
`DuplicateInstallation` and do not start a workload. When the active resource
is deleted, the next installation waits for the previous Core pod to exit.
During cleanup, `CoreAvailable` has the reason `PreviousInstallationCleanup`.

The `CoreAvailable` condition reports Core readiness. While Core is not ready,
it reports the container failure reason, such as `CrashLoopBackOff`, or the
`ReconcileError` reason when the operator cannot apply a resource.

The operator's debug logs show the Core generation being reconciled and changes
to its Deployment, Services, data PVC, and Ingresses. For both `RHAFPortalCore`
and `RHAFMCPServer`, a change to a failure condition produces an error log
after the status update succeeds. Expected waits and recovery appear at debug
level. A retry with the same condition does not repeat the condition log.

The operator reconciles the labels on the data PVC and retains its storage settings. When you delete
the `RHAFPortalCore`, Kubernetes deletes the Deployment and Services. The PVC
stays. Delete the PVC manually to remove Core data.

To move Core to another namespace, back up the data and export the Core
manifest. Delete `RHAFPortalCore` while the original
operator runs. Wait for the old Core Deployment, Pod, and Services to stop
before you uninstall the old operator. Install the operator in the new
namespace, restore the data to the `rhaf-core-data` PVC there, and recreate the
Core resource. Copy any referenced ConfigMap to the new namespace.

### Declare an MCP endpoint

Create a namespaced `RHAFMCPServer` to declare an existing MCP endpoint.
The operator watches declarations in all namespaces. Set `spec.address`
to a URL reachable from Core. For a Service outside the Core namespace,
qualify the Service name with its namespace.

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFMCPServer
metadata:
  name: example-tools
  namespace: tooling
spec:
  address: http://tools.tooling.svc:8080/mcp
  namespaceBase: example-tools
```

Endpoint registration reconciliation follows in a later task.

## Register an MCP endpoint

Create the endpoint resource in the namespace that owns the MCP declaration.
Core must be able to reach the address from its pod.

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFMCPServer
metadata:
  name: kafka-dev-mcp
  namespace: kafka-dev-environment
spec:
  address: http://kafka-mcp.kafka-dev.svc:8080/mcp
  namespaceBase: kafka-dev
  labels:
    rhaf.portal/product-id: kafka
```

For an authenticated endpoint, add the binding IDs to `spec`:

```yaml
  credentialBindings:
    discovery: kafka-token
    invocation: kafka-token
```

Load the binding definitions in the Core configuration before you use their
IDs. Existing `discoveryCredentialBindingID` and
`invocationCredentialBindingID` fields are also accepted. If you supply a
binding in both forms, use the same ID for that binding.

The operator uses `metadata.name` as the Core forward name. Forward names are
unique across the Core installation, including declarations in different
Kubernetes namespaces. The operator reserves labels with the prefixes
`rhaf.operator/` and `rhaf.internal/`.

Read the `Registered` condition to check if Core has applied the declaration.
Matching configurations require no replacement or rediscovery, even when Core
reports that the upstream is unavailable. For an active forward with the same
name and namespace base, the operator reconciles the declared configuration
and source labels even if the forward was registered manually or by another
declaration. Use distinct names across Kubernetes namespaces to avoid replacing
another declaration’s forward. A different namespace base produces an
`ImmutableNamespaceBase` condition reason and the operator skips replacement.
Endpoint deletion cleanup and periodic status refresh are tracked separately.

### Verify the lifecycle API

The operator uses the
[Core lifecycle contract](https://github.com/rhaf-ai/rhaf-portal-core/blob/05ba96e38b7873af60ded48584f2bcecfeb750dd/crates/rhaf-api/openapi.json).
The Go tests simulate its responses. To test create, read, and replacement
against a real implementation, start a disposable Core instance with the
lifecycle routes enabled. Provide an MCP endpoint that Core can reach:

```bash
RHAF_CORE_INTEGRATION_URL=http://127.0.0.1:8080 \
RHAF_MCP_INTEGRATION_ADDRESS=http://mcp-fixture:8080/mcp \
  go test ./controllers -run '^TestCoreLifecycleIntegration$' -count=1 -v
```

The test leaves a uniquely named forward in Core. Discard the test instance
and its data after the check.

## Container images

Each cluster reads images from a different location. Minikube and OpenShift cannot
see an image in the local Podman or Docker store. Use the workflow for your target:

| Target | Command | Where the image goes |
|---|---|---|
| Local container store | `make image-local` | Podman or Docker on your workstation |
| Minikube | `make image-minikube` | The Minikube container runtime |
| OpenShift | `make image-openshift` | The OpenShift integrated registry |
| Release registry | `make build-image`, `make build-image-manifest` | A remote registry, such as Quay.io |

`make dev-minikube` and `make dev-openshift-local` build the image for their
cluster, then deploy the chart. See [Development clusters](#development-clusters).

### Build a local image

Build a single-architecture image in the local container store. Podman is the
default. Set `CONTAINER_TOOL=docker` to use Docker:

```bash
make image-local
make image-local CONTAINER_TOOL=docker
make image-local HELM_IMAGE=localhost/rhaf-portal-operator:dev
```

The image name comes from `HELM_IMAGE`. The default is
`quay.io/rhaf-ai/rhaf-portal-operator:dev`. This target does not push the image.

### Build an image for Minikube

Minikube runs its own container runtime. Build the image directly in Minikube:

```bash
minikube start
make image-minikube
```

`make dev-minikube` sets `imagePullPolicy: IfNotPresent`. The cluster uses the
image in Minikube and does not pull it from Quay.io.

### Build and push an image to OpenShift

The OpenShift integrated registry has two addresses:

- The external route. Use it to push images from your workstation.
- The internal service, `image-registry.openshift-image-registry.svc:5000`.
  Use it in pod specifications, such as `OPENSHIFT_HELM_IMAGE` and `spec.image`.

OpenShift Local enables the external route by default. On other clusters, enable
it first:

```bash
oc patch configs.imageregistry.operator.openshift.io/cluster \
  --type merge -p '{"spec":{"defaultRoute":true}}'
```

Log in with a user token, then build and push the operator image:

```bash
oc login -u kubeadmin -p '<password>' https://api.crc.testing:6443
make image-openshift
```

`make image-openshift` runs this procedure:

1. Gets your token with `oc whoami -t`. A login with a client certificate, such
   as `system:admin`, has no token and cannot push.
2. Gets the external registry route. Set `OPENSHIFT_REGISTRY` to skip this step.
3. Creates the `HELM_NAMESPACE` project (default `rhaf-system`) if it does not
   exist. An image stream exists only in a project.
4. Logs in to the registry with the token.
5. Builds and pushes `<route>/<HELM_NAMESPACE>/rhaf-portal-operator:<OPENSHIFT_IMAGE_TAG>`.
   The default tag is `dev`.

The build uses the architecture of your workstation. If the cluster nodes use a
different architecture, set `OPENSHIFT_PLATFORM`, for example
`OPENSHIFT_PLATFORM=linux/amd64`.

To build and push the Core image from a `rhaf-portal-core` checkout, set
`CORE_DIR` to the checkout directory:

```bash
make image-openshift-core CORE_DIR=../rhaf-portal-core
oc get imagestreams -n rhaf-system
```

Use the internal address for the Core image in the `RHAFPortalCore`:

```yaml
spec:
  image: image-registry.openshift-image-registry.svc:5000/rhaf-system/rhaf-portal-core:dev
```

Service accounts in `rhaf-system` can pull images from the `rhaf-system` image
streams. To pull from another project, grant the `system:image-puller` role.

OpenShift Local uses a self-signed certificate for the route. The default
`OPENSHIFT_TLS_VERIFY=auto` disables TLS verification only for an OpenShift Local
route (`*.apps-crc.testing`). For all other routes, the targets verify the
certificate. Set `OPENSHIFT_TLS_VERIFY` to `true` or `false` to override this.

With Docker, you cannot disable TLS verification for one command. Before you use
`CONTAINER_TOOL=docker` with OpenShift Local, add the route host to
`insecure-registries` in the Docker daemon configuration, then restart Docker.
On Linux, the file is `/etc/docker/daemon.json`. On Docker Desktop, use
**Settings > Docker Engine**:

```json
{
  "insecure-registries": ["default-route-openshift-image-registry.apps-crc.testing"]
}
```

### Publish multi-architecture images

CI uses these targets to publish release images. They are not necessary for
local development.

Manifest publication requires Podman, including when Docker builds the images.
Authenticate the build tool with the registry before pushing architecture images.
Run the build command on both Linux amd64 and Linux arm64 hosts. Then authenticate
Podman and run the manifest command once after both images are available:

```bash
make build-image PUSH=true IMAGE_TAG=REGISTRY/GROUP/rhaf-portal-operator:TAG
podman login REGISTRY
make build-image-manifest IMAGE_TAG=REGISTRY/GROUP/rhaf-portal-operator:TAG
```

The build adds an architecture suffix, such as `-amd64`. The manifest publishes
the combined tag. Podman combines all entries from the architecture tags,
including tags that are themselves image indexes.

## Development clusters

The operator runs with the service-account credentials supplied by a Kubernetes
or OpenShift cluster. It reconciles finalizers for `RHAFPortalCore` and
`RHAFMCPServer`, serves metrics on port 8080, and serves health probes on port
8081.

For Minikube development, start the cluster, then build the image in Minikube and
deploy the Helm chart:

```bash
minikube start
make dev-minikube
```

For OpenShift Local development, log in, then build and push the image to the
OpenShift registry and deploy the Helm chart:

```bash
crc start
eval "$(crc oc-env)"
oc login -u kubeadmin -p '<CRC password>'
make dev-openshift-local
```

`make dev-openshift-local` deploys the image that it pushed, with the internal
registry address
`image-registry.openshift-image-registry.svc:5000/<HELM_NAMESPACE>/rhaf-portal-operator:<OPENSHIFT_IMAGE_TAG>`,
and `imagePullPolicy: Always`. It stops with an error if you set `HELM_IMAGE` or
`OPENSHIFT_HELM_IMAGE`.

To deploy an image without a build, use `make deploy-openshift-local`. Set
`OPENSHIFT_HELM_IMAGE` to select the image. `HELM_IMAGE` on the command line also
sets it. Use this target if you log in with a client certificate:

```bash
make deploy-openshift-local OPENSHIFT_HELM_IMAGE=quay.io/rhaf-ai/rhaf-portal-operator:dev
```

The development targets rebuild the image with the same tag. After the chart is
deployed, they restart the operator Deployment, so that the pod uses the new
image. The Minikube target uses `kubectl` for the restart. The OpenShift targets
use `oc`. Set `KUBECTL` or `OC` to use a different command.

Both targets install the CRDs, RBAC, singleton admission policy and binding, and a single manager
Deployment through the chart in `charts/rhaf-portal-operator`. The packaged
installation bundle is tracked in issue #8.

## CI and releases

- `pr-build`: Go build, tests, formatting, lint, vulnerability scan, and container builds.
- `main-build`: the same Go checks, plus native Linux amd64 and arm64 images and a combined manifest.
- `lychee-links`: Markdown links and formatting.
- `early-access`: manually publish four-platform archives and rolling prereleases.
- `release`: publish versioned archives and images from a version tag or manual run.

Container publication uses organization variables `CONTAINER_REGISTRY` and
`CONTAINER_GROUP`, plus secrets `QUAY_USERNAME` and `QUAY_PASSWORD`. Configure all
four before running a publishing workflow. GitHub releases use the workflow's
`GITHUB_TOKEN`. Release publication waits for container manifests.

Stable release versions use `MAJOR.MINOR.PATCH`. Push a tag such as `v0.1.0`, or
run `release` manually with version `0.1.0`. Run `early-access` manually with
`currentDevelopmentVersion`, such as `0.1.0-dev`.

Release workflows package Linux and macOS binaries for amd64 and arm64. Each
archive includes the binary, README, and license. The release includes SHA-256
checksums. To create an archive locally:

```bash
make release-archive VERSION=0.1.0 PLATFORM=linux-x86_64
```

Supported platform names are `linux-x86_64`, `linux-aarch64`, `macos-x86_64`, and
`macos-aarch64`. Archives are written to `dist/`.

Dependabot checks Go modules, GitHub Actions, and container base images weekly.

## License

[Apache License 2.0](LICENSE).
