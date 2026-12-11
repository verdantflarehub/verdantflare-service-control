#!/usr/bin/env bash
set -euo pipefail

kube() { kubectl --context verdantflare -n verdantflare "$@"; }

check_image() {
  local component=$1 expected=$2 digest=$3 config=$4 deployment selector
  [[ "$digest" =~ ^sha256:[a-f0-9]{64}$ && "$config" =~ ^sha256:[a-f0-9]{64}$ ]]
  kube rollout status "deployment/$component" --timeout=60s >&2
  deployment=$(kube get deployment "$component" -o json)
  jq -e --arg name "$component" --arg image "$expected" --arg digest "$digest" '
    any(.spec.template.spec.containers[]; .name==$name and (.image==$image or .image==($image+"@"+$digest)))
  ' <<< "$deployment" >/dev/null
  selector=$(jq -er '.spec.selector | select((.matchExpressions // [] | length)==0) |
    .matchLabels | to_entries | map(.key+"="+.value) | join(",") | select(length>0)' <<< "$deployment")
  kube get pods -l "$selector" -o json | jq -e --arg name "$component" --arg digest "$digest" --arg config "$config" '
    [.items[] | select(.metadata.deletionTimestamp==null)] |
    length>0 and all(.[];
      any(.status.conditions[]?; .type=="Ready" and .status=="True") and
      any(.status.containerStatuses[]?; .name==$name and .ready and
        ((.imageID // "" | split("://")[-1]) as $id | $id==$config or ($id|endswith("@"+$digest)))))
  ' >/dev/null
  jq -er '.metadata.resourceVersion' <<< "$deployment"
}

check_image verdantflare-hub "${EXPECTED_HUB%@*}" "${EXPECTED_HUB##*@}" "$VERIFIED_HUB_CONFIG" >/dev/null
check_image verdantflare-service-control "$EXPECTED" "$BASE_DIGEST" "$VERIFIED_CONTROL_CONFIG"
