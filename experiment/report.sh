#!/bin/sh
# Print what each approach logged, and the claims of the token files.
dir=/tmp/oidc-exp
claims() {
  p=$(cut -d. -f2 "$1" | tr '_-' '/+')
  case $(( ${#p} % 4 )) in 2) p="$p==" ;; 3) p="$p=" ;; esac
  echo "$p" | base64 -d 2>/dev/null | tr ',' '\n' | grep -E '"(iat|exp|aud|sub)"'
}
date -u +"now: %FT%TZ (%s)"
for f in helper.log refresher.log refresher.err; do
  [ -f "$dir/$f" ] && { echo "== $f"; cat "$dir/$f"; }
done
for t in token.first token; do
  [ -s "$dir/$t" ] && { echo "== claims of $t"; claims "$dir/$t"; }
done
echo "== processes"; ps -o pid,pgid,etime,args | grep -v ps || true
