#!/usr/bin/env bash
# build_k8s.sh — build + push the batonboard image to ECR, then helm
# install/upgrade onto an EKS cluster.
#
# Usage:
#   sh deploy/build_k8s.sh deploy <eks_cluster> <version> <env> <region> [aws_profile]
#
# Example:
#   sh deploy/build_k8s.sh deploy my-eks-cluster 1.0.123 example us-east-1 my-aws-profile
#
# Env overrides:
#   ECR_REPO     full ECR repo URI (default derives from ACCOUNT_ID + REGION)
#   ACCOUNT_ID   AWS account id (required if ECR_REPO unset)
#   NAMESPACE    k8s namespace (default: the <env> arg)
#   SKIP_BUILD   "1" to skip docker build/push (helm-only redeploy)
set -euo pipefail

ACTION="${1:?usage: build_k8s.sh deploy <cluster> <version> <env> <region> [profile]}"
CLUSTER="${2:?missing eks cluster}"
VERSION="${3:?missing version}"
ENVIRONMENT="${4:?missing env (e.g. int)}"
REGION="${5:?missing region (e.g. us-east-1)}"
PROFILE="${6:-}"

if [ "$ACTION" != "deploy" ]; then
  echo "unknown action: $ACTION (only 'deploy' is supported)" >&2
  exit 2
fi

SHELL_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SHELL_DIR/.." && pwd)"
SERVICE_NAME="batonboard"
NAMESPACE="${NAMESPACE:-$ENVIRONMENT}"
CHART_DIR="$SHELL_DIR/$SERVICE_NAME/chart"
VALUES_FILE="$SHELL_DIR/$SERVICE_NAME/values/values-${ENVIRONMENT}.yaml"

if [ -z "${ECR_REPO:-}" ]; then
  : "${ACCOUNT_ID:?set ECR_REPO or ACCOUNT_ID}"
  ECR_REPO="${ACCOUNT_ID}.dkr.ecr.${REGION}.amazonaws.com/${SERVICE_NAME}"
fi
IMAGE="${ECR_REPO}:${VERSION}"

PROFILE_ARG=""
[ -n "$PROFILE" ] && PROFILE_ARG="--profile $PROFILE"

echo ">> service=$SERVICE_NAME env=$ENVIRONMENT ns=$NAMESPACE region=$REGION version=$VERSION"
echo ">> image=$IMAGE"

if [ "${SKIP_BUILD:-0}" != "1" ]; then
  echo ">> ECR login"
  aws ecr get-login-password --region "$REGION" $PROFILE_ARG \
    | docker login --username AWS --password-stdin "${ECR_REPO%/*}"

  # Note: the ECR repo must already exist if the deploy role can push/pull
  # but can't create repos.
  echo ">> docker build (Go API + embedded SPA)"
  # VITE_BASE_PATH bakes the SPA's URL prefix; must match the chart's BASE_PATH
  # env. Empty by default (root); set it (e.g. /kanban) when serving on a
  # path-routed shared host.
  docker build \
    --build-arg VERSION="$VERSION" \
    --build-arg VITE_BASE_PATH="${VITE_BASE_PATH:-}" \
    -t "$IMAGE" "$REPO_ROOT"

  echo ">> docker push"
  docker push "$IMAGE"
fi

echo ">> kubeconfig for $CLUSTER"
aws eks --region "$REGION" $PROFILE_ARG update-kubeconfig \
  --name "$CLUSTER" --kubeconfig "$SHELL_DIR/kubeconfig"
export KUBECONFIG="$SHELL_DIR/kubeconfig"

echo ">> ensure namespace $NAMESPACE"
kubectl get ns "$NAMESPACE" >/dev/null 2>&1 \
  || kubectl create ns "$NAMESPACE"

# Recover a stuck release before upgrading. If a previous run's `helm --wait`
# timed out (e.g. the pod CrashLooped), the release is left in a pending-*
# state and helm refuses the next op with "another operation is in progress".
# Clear it: rollback to the last deployed revision if one exists, else (a
# never-succeeded first install) uninstall so the install below starts clean.
HELM_STATUS="$(helm status "$SERVICE_NAME" -n "$NAMESPACE" -o json 2>/dev/null \
  | sed -n 's/.*"status":"\([^"]*\)".*/\1/p' | head -1 || true)"
case "$HELM_STATUS" in
  pending-install)
    echo ">> release stuck in pending-install — uninstalling before reinstall"
    helm uninstall "$SERVICE_NAME" -n "$NAMESPACE" --wait || true
    ;;
  pending-upgrade|pending-rollback)
    echo ">> release stuck in $HELM_STATUS — rolling back to last good revision"
    helm rollback "$SERVICE_NAME" -n "$NAMESPACE" --wait || true
    ;;
esac

echo ">> helm upgrade --install"
# Pin image.repository to the exact ECR repo we just built/pushed so the chart
# can't drift from the build (values-<env>.yaml's repository is a placeholder).
helm upgrade --install --wait --timeout 5m "$SERVICE_NAME" "$CHART_DIR" \
  -f "$VALUES_FILE" \
  --set image.repository="$ECR_REPO" \
  --set appVersion="$VERSION" \
  --namespace "$NAMESPACE"

echo ">> done. rollout status:"
kubectl rollout status -n "$NAMESPACE" deploy/"$SERVICE_NAME" --timeout=5m
