#!/usr/bin/env bash
# AWS setup for the kalfda walking-skeleton demo (REAL SQS + IRSA).
#
# Admin tooling is out of scope for the platform proper - the Credential
# CR is the seam. This script is the demo's stand-in for that admin
# tooling: it provisions what an enterprise's tooling would.
#
# What it creates (idempotent-ish; safe to re-run):
#   * the SQS queue kalfda-order-processor
#   * the S3-hosted OIDC mirror (self-managed-cluster IRSA: the cluster's
#     SA-token discovery doc + JWKS, publicly reachable with a trusted
#     cert, since the API server serves a self-signed chain)
#   * the IAM OIDC provider + the kalfda-order-processor role (trust:
#     system:serviceaccount:<ns>:order-processor) with an sqs-consume
#     policy
#   * patches the cluster's serviceAccountIssuer to the mirror
#     (NOTE: cluster-affecting - rolls the API servers once)
#
# The mirror must be REFRESHED when the cluster's service-account
# signing keys rotate (re-run this script; it re-uploads the JWKS).
#
# Usage: AWS_PROFILE=maschmid-serverless-qe ./aws-setup.sh [namespace]
set -euo pipefail

export AWS_PROFILE="${AWS_PROFILE:-maschmid-serverless-qe}"
NS="${1:-kalfda-build}"
ACCOUNT=$(aws sts get-caller-identity --query Account --output text)
REGION=$(aws configure get region)
BUCKET="kalfda-oidc-$ACCOUNT"
ISSUER="https://$BUCKET.s3.$REGION.amazonaws.com"
QUEUE_NAME=kalfda-order-processor
QUEUE_URL="https://sqs.$REGION.amazonaws.com/$ACCOUNT/$QUEUE_NAME"
QUEUE_ARN="arn:aws:sqs:$REGION:$ACCOUNT:$QUEUE_NAME"
ROLE_NAME=kalfda-order-processor

echo "account: $ACCOUNT  region: $REGION  namespace: $NS"

# --- 1. SQS queue -----------------------------------------------------
aws sqs create-queue --queue-name $QUEUE_NAME \
    --attributes '{"VisibilityTimeout":"30"}' --query QueueUrl --output text >/dev/null
echo "queue: $QUEUE_URL"

# --- 2. S3 OIDC mirror ------------------------------------------------
aws s3api create-bucket --bucket $BUCKET --region $REGION \
    --create-bucket-configuration LocationConstraint=$REGION >/dev/null 2>&1 || true
aws s3api put-public-access-block --bucket $BUCKET \
    --public-access-block-configuration BlockPublicAcls=false,IgnorePublicAcls=false,BlockPublicPolicy=false,RestrictPublicBuckets=false
aws s3api put-bucket-policy --bucket $BUCKET --policy \
    "{\"Version\":\"2012-10-17\",\"Statement\":[{\"Sid\":\"PublicRead\",\"Effect\":\"Allow\",\"Principal\":\"*\",\"Action\":\"s3:GetObject\",\"Resource\":\"arn:aws:s3:::$BUCKET/*\"}]}"

# fetch discovery + jwks WITH cluster credentials (the endpoints reject
# anonymous reads) and rewrite issuer/jwks_uri to the mirror
oc get --raw /.well-known/openid-configuration | python3 -c "
import json, sys
d = json.load(sys.stdin)
d['issuer'] = '$ISSUER'
d['jwks_uri'] = '$ISSUER/openid/v1/jwks'
print(json.dumps(d, indent=1))" > /tmp/kalfda-oidc-discovery.json
oc get --raw /openid/v1/jwks > /tmp/kalfda-oidc-jwks.json
aws s3 cp /tmp/kalfda-oidc-discovery.json s3://$BUCKET/.well-known/openid-configuration --content-type application/json >/dev/null
aws s3 cp /tmp/kalfda-oidc-jwks.json s3://$BUCKET/openid/v1/jwks --content-type application/json >/dev/null
echo "oidc mirror: $ISSUER"

# --- 3. point the cluster's issuer at the mirror ----------------------
# (cluster-affecting: rolls the API servers once; tokens then carry the
# public issuer - the prerequisite for AWS federation)
oc patch authentication.config.openshift.io cluster --type merge \
    -p "{\"spec\":{\"serviceAccountIssuer\":\"$ISSUER\"}}"
echo "serviceAccountIssuer set (API servers roll once)"

# --- 4. IAM OIDC provider + role --------------------------------------
THUMB=$(echo | openssl s_client -servername $BUCKET.s3.$REGION.amazonaws.com \
    -connect $BUCKET.s3.$REGION.amazonaws.com:443 2>/dev/null \
    | openssl x509 -fingerprint -sha1 -noout | cut -d= -f2 | tr -d ':')
aws iam create-open-id-connect-provider --url $ISSUER --thumbprint-list $THUMB \
    --client-id-list sts.amazonaws.com >/dev/null 2>&1 || true

cat > /tmp/kalfda-trust.json <<EOF
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Principal": {"Federated": "arn:aws:iam::$ACCOUNT:oidc-provider/$BUCKET.s3.$REGION.amazonaws.com"},
    "Action": "sts:AssumeRoleWithWebIdentity",
    "Condition": {"StringEquals": {"$BUCKET.s3.$REGION.amazonaws.com:sub": "system:serviceaccount:$NS:order-processor"}}
  }]
}
EOF
aws iam update-assume-role-policy --role-name $ROLE_NAME --policy-document file:///tmp/kalfda-trust.json >/dev/null 2>&1 \
  || aws iam create-role --role-name $ROLE_NAME --assume-role-policy-document file:///tmp/kalfda-trust.json >/dev/null

cat > /tmp/kalfda-policy.json <<EOF
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": ["sqs:ReceiveMessage","sqs:DeleteMessage","sqs:GetQueueAttributes","sqs:GetQueueUrl"],
    "Resource": "$QUEUE_ARN"
  }]
}
EOF
aws iam put-role-policy --role-name $ROLE_NAME --policy-name sqs-consume \
    --policy-document file:///tmp/kalfda-policy.json

echo
echo "role: arn:aws:iam::$ACCOUNT:role/$ROLE_NAME"
echo
echo "Credential CR to apply (the seam this setup plugs into):"
cat <<EOF
apiVersion: kalfda.org/v1alpha1
kind: Credential
metadata:
  name: sqs-order-processor
  namespace: $NS
spec:
  kind: aws-irsa
  roleArn: arn:aws:iam::$ACCOUNT:role/$ROLE_NAME
  permittedSources:
    - $QUEUE_URL
EOF
