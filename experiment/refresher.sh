#!/bin/sh
# Background refresher: rewrite the web identity token file every $1 seconds.
dir=/tmp/oidc-exp
while :; do
  if circleci run oidc get --v3 --claims '{"aud":"sts.amazonaws.com"}' > "$dir/token.new" 2>> "$dir/refresher.err"; then
    mv "$dir/token.new" "$dir/token"
    echo "$(date -u +%FT%TZ) refreshed" >> "$dir/refresher.log"
  else
    echo "$(date -u +%FT%TZ) FAILED" >> "$dir/refresher.log"
  fi
  sleep "${1:-300}"
done
