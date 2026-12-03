# Controlled watcher producer

This fixture uses the producer from the reviewed watcher exercise.
The source version is SBR `ea13b62d063e21e0ebbdbc3d70c4e1eae7ddb84e`.
The `bpnwatcher` component is the only case that uses this helper image.
The 22 full cases retain their native fault controls.

The producer process writes valid heartbeat frames to `/dev/sbr-probe`.
It uses direct I/O, flushes each submission, and reads the frame again.
The next submission advertises the completed sequence from that check.
The process reads control files from `/control`.
The process writes its counters and identity to `/control/status.json`.
The test runs `/producer start`, `/producer status`, `/producer pause`, and `/producer resume` in the recorded container.
The producer has no Kubernetes API token.

Build and publish the image separately from the test runner.
Use a clean checkout at the pinned SBR commit.
The source imports SBR internal packages, so the build context must contain that checkout.
For example:

```bash
export SYSTEM_TESTS=/absolute/path/to/system-tests
export SBR_CONTEXT=/tmp/sbr-watcher-producer
export PRODUCER_TAG=quay.io/your-project/sbr-watcher-test:ea13b62d
export PRODUCER_PLATFORM=linux/amd64

git clone https://github.com/pranavgaikwad/storage-based-remediation.git "$SBR_CONTEXT"
git -C "$SBR_CONTEXT" checkout --detach ea13b62d063e21e0ebbdbc3d70c4e1eae7ddb84e
mkdir -p "$SBR_CONTEXT/watcher-test"
cp "$SYSTEM_TESTS/tests/sbr-operator/tests/testdata/bpnwatcher/producer.go" "$SBR_CONTEXT/watcher-test/producer.go"
podman build --platform "$PRODUCER_PLATFORM" --file "$SYSTEM_TESTS/tests/sbr-operator/tests/testdata/bpnwatcher/producer.Containerfile" \
  --tag "$PRODUCER_TAG" "$SBR_CONTEXT"
podman push --digestfile /tmp/sbr-watcher-producer.digest "$PRODUCER_TAG"
export SBR_WATCHER_TEST_PRODUCER_IMAGE="${PRODUCER_TAG%:*}@$(cat /tmp/sbr-watcher-producer.digest)"
podman rmi "$PRODUCER_TAG"
```

Set `PRODUCER_PLATFORM` to the target workers' architecture before the separate image build.
For example, AMD64 workers require `linux/amd64`, including when the builder runs on an ARM Mac.
Check the workers with `oc get nodes -o custom-columns=NAME:.metadata.name,ARCH:.status.nodeInfo.architecture`.

The runner requires `SBR_WATCHER_TEST_PRODUCER_IMAGE` as `registry/repository@sha256:<64 lowercase hexadecimal digits>`.
It records the requested digest and the container's effective `status.containerStatuses[].imageID`.
It does not build, install, grant permissions, or publish images.

The administrator must permit raw Block volume access for the dedicated service account `sbr-watchtest-producer`.
Use the operator namespace that the suite configures.
The test preserves an existing account.
If the account is absent, the test creates the same named account with its run label.
The test deletes only an account that it created.

On OpenShift, an administrator can pre-create this account and authorize a suitable existing SCC for that account only.
The documented producer runs as UID 0 without privileged mode or added capabilities.
For a lab that approves the existing `anyuid` SCC:

```bash
export SBR_NAMESPACE=openshift-workload-availability
oc create serviceaccount sbr-watchtest-producer --namespace "$SBR_NAMESPACE"
oc adm policy add-scc-to-user anyuid \
  -z sbr-watchtest-producer --namespace "$SBR_NAMESPACE"
```

Use the lab's narrower SCC if its raw Block policy requires one.
Do not grant an SCC to all service accounts in the namespace.
The test does not change SCC grants.
The normal SBR installation must separately supply the production watcher account, its SCC access, and its API permissions.
The test requires the real watcher Pod to become Ready with the exact assigned claim.

The component keeps `/dev/sbr-probe` mounted while submissions are paused.
It directly reads the same 4096-byte slot from the remote kernel RBD mapping.
It compares the SHA256 digest across the paused interval.
The watcher alone must publish the expected condition transitions.
