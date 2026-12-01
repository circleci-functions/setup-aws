#!/bin/sh
# credential_process helper: mint a fresh V3 OIDC token and exchange it with STS.
# The AWS SDK runs this again whenever the credentials it returned expire.
set -eu
role_arn=$1
dir=/tmp/oidc-exp
circleci run oidc get --v3 --claims '{"aud":"sts.amazonaws.com"}' > "$dir/token"
[ -e "$dir/token.first" ] || cp "$dir/token" "$dir/token.first"
creds=$(AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null aws sts assume-role-with-web-identity \
  --no-sign-request --region us-east-1 --role-arn "$role_arn" \
  --role-session-name "oidc-exp-${CIRCLE_BUILD_NUM:-local}" --web-identity-token "$(cat "$dir/token")" \
  --query '{Version: `1`, AccessKeyId: Credentials.AccessKeyId, SecretAccessKey: Credentials.SecretAccessKey, SessionToken: Credentials.SessionToken, Expiration: Credentials.Expiration}' \
  --output json)
echo "$(date -u +%FT%TZ) issued credentials, $(echo "$creds" | grep Expiration | tr -d ' ,')" >> "$dir/helper.log"
echo "$creds"
