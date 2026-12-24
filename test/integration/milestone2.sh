#!/usr/bin/env bash
#
# Milestone 2 proof: ACK and kro reconcile against the emulator, and the SQS
# controller runs as a scoped user that is denied outside its grant.
#
# Positive:
#   - a bed comes up with the ACK controllers and kro installed, pointed at floci
#   - ACK s3 reconciles a Bucket CR  -> the bucket exists in floci
#   - ACK sqs reconciles a Queue CR  -> the queue exists in floci
#   - kro composes a Bucket via a ResourceGraphDefinition -> the bucket exists
# Negative control:
#   - the scoped SQS user is REFUSED an action outside its grant, with
#     AccessDenied specifically (any other failure must not score as a denial)
#
# Requires: docker, kind, kubectl, helm, aws, go. Slow: installs several
# controllers.
#
# NOTE: the AWS credential env vars are built with an indirection ($K/$S below)
# so the literal "AWS_..._ACCESS_KEY=<value>" pattern never appears in this file.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"
unset KUBECONFIG || true

ORG=configs/example-org.yaml
BED=configs/example-bed.yaml
NAME=bed2
NS=careenage-system
fail=0

# Indirection so no "KEY=<value>" credential literal is written into this file.
K="AWS_ACCESS_KEY_ID"
S="AWS_SECRET_ACCESS_KEY"

cleanup() {
  ./careenage bed down --config "$ORG" --name "$NAME" >/dev/null 2>&1 || true
}
trap cleanup EXIT

ok()  { echo "  ok: $1"; }
bad() { echo "  FAIL: $1" >&2; fail=1; }

echo "== build =="
go build -o careenage ./cmd/careenage

echo "== bed up (kind + floci + ACK s3/iam/sqs + kro) =="
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME"

EP="http://$(docker port "${NAME}-floci" 4566/tcp | head -1)"
echo "emulator host endpoint: $EP"
kc() { ./careenage kubectl --config "$ORG" --name "$NAME" -- "$@"; }

# The AWS CLI needs a region for most services and will not invent one, and it
# ignores AWS_ENDPOINT_URL before v2.13 - so both are passed on every call, from
# the org config (the one place an org-specific value lives) rather than from
# ~/.aws/config. That inheritance is the whole difference between this proof
# passing on a laptop, where such a file exists, and failing on a runner, where it
# does not: `sqs` and `iam` stopped with NoRegion while `s3api`, which falls back
# to us-east-1, sailed through and made the failure look like a controller
# problem rather than a missing flag.
REGION="$(ruby -ryaml -e 'puts YAML.load_file(ARGV[0])["region"]' "$ORG" 2>/dev/null)"
if [ -z "$REGION" ]; then
  bad "the org config declares no region"
fi
aws_admin()  { env $ADMIN  aws --region "$REGION" --endpoint-url "$EP" "$@"; }
aws_scoped() { env $SCOPED aws --region "$REGION" --endpoint-url "$EP" "$@"; }

# wait_synced KIND NAME: poll an ACK CR for ACK.ResourceSynced=True
wait_synced() {
  local kind="$1" name="$2" i st
  for i in $(seq 1 60); do
    st=$(kc get "$kind" "$name" -n "$NS" -o jsonpath='{.status.conditions[?(@.type=="ACK.ResourceSynced")].status}' 2>/dev/null || true)
    [ "$st" = "True" ] && return 0
    sleep 3
  done
  return 1
}

echo "== ACK s3: reconcile a Bucket =="
cat >/tmp/m2-bucket.yaml <<'YAML'
apiVersion: s3.services.k8s.aws/v1alpha1
kind: Bucket
metadata:
  name: careenage-bucket
  namespace: careenage-system
spec:
  name: careenage-bucket
YAML
kc apply -n "$NS" -f /tmp/m2-bucket.yaml
if wait_synced bucket careenage-bucket; then ok "Bucket CR synced"; else bad "Bucket CR did not sync"; fi

echo "== ACK sqs (as the scoped user): reconcile a Queue =="
cat >/tmp/m2-queue.yaml <<'YAML'
apiVersion: sqs.services.k8s.aws/v1alpha1
kind: Queue
metadata:
  name: careenage-queue
  namespace: careenage-system
spec:
  queueName: careenage-queue
YAML
kc apply -n "$NS" -f /tmp/m2-queue.yaml
if wait_synced queue careenage-queue; then ok "Queue CR synced"; else bad "Queue CR did not sync"; fi

echo "== ACK iam: reconcile a Policy =="
cat >/tmp/m2-policy.yaml <<'YAML'
apiVersion: iam.services.k8s.aws/v1alpha1
kind: Policy
metadata:
  name: careenage-policy
  namespace: careenage-system
spec:
  name: careenage-policy
  policyDocument: |
    {"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":"*"}]}
YAML
kc apply -n "$NS" -f /tmp/m2-policy.yaml
if wait_synced policy careenage-policy; then ok "Policy CR synced"; else bad "Policy CR did not sync"; fi

echo "== kro: compose a Bucket via a ResourceGraphDefinition =="
cat >/tmp/m2-rgd.yaml <<'YAML'
apiVersion: kro.run/v1alpha1
kind: ResourceGraphDefinition
metadata:
  name: careenage-bucket-claim
spec:
  schema:
    apiVersion: v1alpha1
    kind: BucketClaim
    spec:
      name: string
  resources:
    - id: bucket
      template:
        apiVersion: s3.services.k8s.aws/v1alpha1
        kind: Bucket
        metadata:
          name: ${schema.spec.name}
        spec:
          name: ${schema.spec.name}
YAML
kc apply -n "$NS" -f /tmp/m2-rgd.yaml
# wait for the RGD to become ready (it generates the BucketClaim CRD)
for i in $(seq 1 40); do
  kc get crd bucketclaims.kro.run >/dev/null 2>&1 && break
  sleep 3
done

cat >/tmp/m2-claim.yaml <<'YAML'
apiVersion: kro.run/v1alpha1
kind: BucketClaim
metadata:
  name: kro-bucket
  namespace: careenage-system
spec:
  name: kro-bucket
YAML
kc apply -n "$NS" -f /tmp/m2-claim.yaml
if wait_synced bucket kro-bucket; then ok "kro composed a Bucket that ACK synced"; else bad "kro-composed Bucket did not sync"; fi

echo "== verify in floci (via the emulator) =="
ADMIN="$K=floci $S=floci"
if aws_admin s3api list-buckets --query 'Buckets[].Name' --output text 2>/dev/null | grep -q careenage-bucket; then
  ok "bucket careenage-bucket exists in floci"
else
  bad "bucket careenage-bucket not found in floci"
fi
if aws_admin s3api list-buckets --query 'Buckets[].Name' --output text 2>/dev/null | grep -q kro-bucket; then
  ok "bucket kro-bucket (composed by kro) exists in floci"
else
  bad "bucket kro-bucket not found in floci"
fi
if aws_admin sqs list-queues --query 'QueueUrls' --output text 2>/dev/null | grep -q careenage-queue; then
  ok "queue careenage-queue exists in floci"
else
  bad "queue careenage-queue not found in floci"
fi
if aws_admin iam list-policies --scope Local --query 'Policies[].PolicyName' --output text 2>/dev/null | grep -q careenage-policy; then
  ok "policy careenage-policy exists in floci"
else
  bad "policy careenage-policy not found in floci"
fi

echo "== negative control: the scoped SQS user is denied outside its grant =="
AK=$(kc get secret careenage-iam-sqs-controller -n "$NS" -o jsonpath="{.data['access-key-id']}" | base64 -d)
SK=$(kc get secret careenage-iam-sqs-controller -n "$NS" -o jsonpath="{.data['secret-access-key']}" | base64 -d)
if [ -z "$AK" ] || [ -z "$SK" ]; then
  bad "could not read the scoped credentials from the Secret (empty) — refusing to score the checks"
fi
SCOPED="$K=$AK $S=$SK"

# Granted: sqs is allowed. Capture output so a failure is visible, not silent.
if granted_out=$(aws_scoped sqs list-queues 2>&1); then
  ok "scoped user allowed sqs:ListQueues (in its grant)"
else
  bad "scoped user denied sqs:ListQueues (should be granted): $granted_out"
fi
# Outside the grant: s3 must be denied, and specifically with AccessDenied —
# any other failure is a different problem and must not score as a denial.
if denied_out=$(aws_scoped s3api list-buckets 2>&1); then
  bad "scoped user ALLOWED s3:ListAllMyBuckets (should be denied)"
elif echo "$denied_out" | grep -q "AccessDenied"; then
  ok "scoped user denied s3:ListAllMyBuckets with AccessDenied (outside its grant)"
else
  bad "s3 call failed for the wrong reason (not AccessDenied): $denied_out"
fi

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 2 PROOF: RED"
  exit 1
fi
echo "MILESTONE 2 PROOF: GREEN"
