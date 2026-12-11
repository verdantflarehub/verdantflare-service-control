#!/usr/bin/env bash
# The existing Service keeps its DNS name and both HTTP and Assistant mTLS ports.
# After cutover, failures leave the guarded takeover Deployment serving traffic.
set -euo pipefail

context=${1:?Kubernetes context required}
namespace=${2:?Namespace required}
expected=${3:?Current image required}
target=${4:?Target image required}
asset_profile=${5:-}
primary=verdantflare-service-control
takeover=verdantflare-service-control-catalog-takeover
guard_path=/readyz/catalog-update-enforced

kube() { kubectl --context "$context" --namespace "$namespace" "$@"; }
readiness='any(.spec.template.spec.containers[]; .name == $name and .readinessProbe.httpGet.path == $path and any(.env[]; .name == "CONTROL_CATALOG_UPDATE_ENFORCE" and .value == "true"))'
selector_labels() { jq -r 'to_entries | map("\(.key)=\(.value)") | join(",")' <<< "$1"; }

assert_service_ports() {
  kube get service "$primary" -o json | jq -e '
    .spec.type == "ClusterIP" and .spec.publishNotReadyAddresses != true
    and any(.spec.ports[]; .name == "http" and .targetPort == "http")
    and any(.spec.ports[]; .name == "assistant-mtls" and .targetPort == "assistant-mtls")' >/dev/null
}

switch_service() {
  local previous=$1 next=$2 patch
  patch=$(jq -cn --argjson previous "$previous" --argjson next "$next" '
    [{op:"test",path:"/spec/selector",value:$previous},{op:"replace",path:"/spec/selector",value:$next}]')
  kube patch service "$primary" --type json -p "$patch" >/dev/null
}

wait_for_guarded_endpoints() {
  local selector=$1 names pods attempts=0
  while [ "$attempts" -lt 60 ]; do
    pods=$(kube get pods -l "$selector" -o json)
    names=$(jq -c '[.items[] | select(.metadata.deletionTimestamp == null and any(.status.conditions[]?; .type=="Ready" and .status=="True")) | .metadata.uid]' <<< "$pods")
    if kube get endpointslice -l "kubernetes.io/service-name=$primary" -o json \
      | jq -e --argjson ready "$names" --argjson count "$replicas" '
        ([.items[] | select(any(.ports[]?; .name == "http") and any(.ports[]?; .name == "assistant-mtls"))
           | .endpoints[]? | select(.conditions.ready == true) | .targetRef.uid] | unique | length) >= $count
        and all(.items[].endpoints[]? | select(.conditions.ready != false or .conditions.serving == true);
          .targetRef.kind == "Pod" and (.targetRef.uid as $uid | $ready | index($uid) != null))' >/dev/null; then
      printf 'Guarded endpoints ready for %s (HTTP and Assistant)\n' "$selector"
      return 0
    fi
    attempts=$((attempts + 1))
    sleep 2
  done
  echo 'Guarded Service endpoint reconciliation did not complete' >&2
  return 1
}

wait_for_old_pods() {
  local attempts=0
  while [ "$attempts" -lt 60 ]; do
    if kube get pods -l "app=$primary,owner=sc" -o json | jq -e '.items | length == 0' >/dev/null; then
      printf '%s\n' 'Primary scaled to zero and no original pods remaining'
      return 0
    fi
    attempts=$((attempts + 1))
    sleep 2
  done
  echo 'Old Control pods still exist; leave guarded takeover serving' >&2
  return 1
}

assert_service_ports
kube auth can-i create deployments.apps >/dev/null
kube auth can-i delete deployments.apps >/dev/null
kube auth can-i patch deployments.apps >/dev/null
kube auth can-i patch services >/dev/null
kube auth can-i list pods >/dev/null
kube auth can-i list endpointslices.discovery.k8s.io >/dev/null
kube get endpointslice -l "kubernetes.io/service-name=$primary" -o name >/dev/null
live_selector=$(kube get service "$primary" -o json | jq -cS '.spec.selector')
base=$(kube get deployment "$primary" -o json)
contract_selector=$(jq -c 'if has("skill-version-contract") then {"skill-version-contract":.["skill-version-contract"]} else {} end' <<< "$live_selector")
if [ "$contract_selector" != '{}' ]; then
  jq -e '."skill-version-contract" == "v1"' <<< "$contract_selector" >/dev/null
  jq -e --arg name "$primary" '
    .spec.template.metadata.labels["skill-version-contract"] == "v1"
    and any(.spec.template.spec.containers[]; .name == $name
      and any(.env[]; .name == "CONTROL_SKILL_VERSIONS" and .value == "true"))' <<< "$base" >/dev/null
fi
base_selector=$(jq -cn --arg app "$primary" --argjson contract "$contract_selector" '{app:$app,owner:"sc"} + $contract')
primary_selector=$(jq -c '. + {"catalog-update-enforced":"true"}' <<< "$base_selector")
takeover_selector=$(jq -cn --arg app "$primary" --argjson contract "$contract_selector" '{app:$app,owner:"sc-catalog-takeover","catalog-update-enforced":"true"} + $contract')
jq -e --arg name "$primary" '
  any(.spec.template.spec.containers[]; .name==$name and .readinessProbe.httpGet.port=="http"
    and any(.ports[]; .name=="assistant-mtls" and .containerPort==8443)
    and any(.env[]; .name=="CONTROL_ASSISTANT_MTLS_ADDRESS" and ((.value // "") | length > 0)))' <<< "$base" >/dev/null
original_template=$(jq -cS '.spec.template' <<< "$base")
if [ -n "$asset_profile" ]; then
  test "$live_selector" = "$(jq -cS . <<< "$primary_selector")"
  test "$(jq -r '.metadata.resourceVersion' <<< "$base")" = "$ASSET_BASE_REVISION"
fi
primary_replicas=$(jq -er '.spec.replicas | select(. >= 0)' <<< "$base")
current=$(jq -er --arg name "$primary" '.spec.template.spec.containers[] | select(.name == $name) | .image' <<< "$base")
test "$current" = "$expected"
if [ "$live_selector" = "$(jq -cS . <<< "$takeover_selector")" ]; then
  takeover_active=true
  guarded=$(kube get deployment "$takeover" -o json)
  jq -e --arg name "$primary" --arg path "$guard_path" "$readiness" <<< "$guarded" >/dev/null
  jq -e --arg name "$primary" '
    .metadata.annotations["verdantflare.ai/catalog-takeover-image"] as $staged
    | $staged != null and any(.spec.template.spec.containers[]; .name == $name and .image == $staged)' <<< "$guarded" >/dev/null
  replicas=$(jq -er '.spec.replicas | select(. > 0)' <<< "$guarded")
elif [ "$live_selector" = "$(jq -cS . <<< "$primary_selector")" ]; then
  takeover_active=false
  replicas=$primary_replicas
  jq -e --arg name "$primary" --arg path "$guard_path" "$readiness" <<< "$base" >/dev/null
  fallback=$expected
else
  takeover_active=false
  replicas=$primary_replicas
  test "$live_selector" = "$(jq -cS . <<< "$base_selector")"
  fallback=$target
fi
test "$replicas" -gt 0

# Construct a new template with the existing runtime config and TLS references.
# Make the Deployment selectors mutually exclusive using the existing owner label.
template=$(jq -c --arg image "$target" --arg name "$primary" --arg path "$guard_path" --argjson contract "$contract_selector" '
  .spec.template
  | .metadata.labels += ({"catalog-update-enforced":"true"} + $contract)
  | .spec.containers |= map(if .name == $name then
      .image=$image | .imagePullPolicy="Always"
      | .env=((.env // []) | map(select(.name != "CONTROL_CATALOG_UPDATE_ENFORCE"))) + [{name:"CONTROL_CATALOG_UPDATE_ENFORCE",value:"true"}]
      | .readinessProbe.httpGet.path=$path
    else . end)' <<< "$base")
fallback_template=$template
if [ -n "$asset_profile" ]; then
  fallback_template=$original_template
  template=$(kube patch --local -f - --type strategic --patch-file "$asset_profile" -o json \
    <<< "$(jq --argjson target "$template" '.spec.template=$target' <<< "$base")" | jq -ce '.spec.template')
fi
if [ "$takeover_active" = false ]; then
  jq --arg name "$takeover" --arg container "$primary" --arg image "$fallback" --argjson count "$replicas" \
   --argjson selector "$takeover_selector" --argjson template "$fallback_template" -n '
  {apiVersion:"apps/v1",kind:"Deployment",metadata:{name:$name,labels:$selector,annotations:{"verdantflare.ai/catalog-takeover-image":$image}},
   spec:{replicas:$count,selector:{matchLabels:$selector},template:($template
     | .metadata.labels += $selector | .spec.containers |= map(if .name == $container then .image=$image else . end))}}' \
    | kube create -f - >/dev/null
fi
if ! kube rollout status "deployment/$takeover" --timeout=5m; then
  if [ "$takeover_active" = false ] && [ "$(kube get service "$primary" -o json | jq -cS '.spec.selector')" = "$live_selector" ]; then
    kube delete deployment "$takeover" --wait=false >/dev/null
  fi
  exit 1
fi

# Only start draining or rolling the primary after both Service ports are
# served exclusively by the takeover. Keep this deployment on failures.
if [ "$takeover_active" = false ]; then
  switch_service "$live_selector" "$takeover_selector"
fi
wait_for_guarded_endpoints "$(selector_labels "$takeover_selector")"
if [ "$primary_replicas" -gt 0 ]; then
  scale_patch=$(jq -cn --argjson initial "$original_template" --argjson count "$primary_replicas" '
    [{op:"test",path:"/spec/template",value:$initial},
     {op:"test",path:"/spec/replicas",value:$count},{op:"replace",path:"/spec/replicas",value:0}]')
  kube patch deployment "$primary" --type json -p "$scale_patch" >/dev/null
fi
wait_for_old_pods

base=$(kube get deployment "$primary" -o json)
test "$(jq -cS '.spec.template' <<< "$base")" = "$original_template"
patch=$(jq -cn --argjson template "$template" --argjson count "$replicas" \
  --arg version "$(jq -er '.metadata.resourceVersion' <<< "$base")" \
  --arg expected "$expected" --arg name "$primary" --argjson base "$base" '
  if ($base.spec.template.spec.containers | map(select(.name==$name))[0].image) != $expected then error("primary changed during cutover") else
  [{op:"test",path:"/metadata/resourceVersion",value:$version},
   {op:"test",path:"/spec/replicas",value:0},
   {op:"replace",path:"/spec/template",value:$template},
   {op:"replace",path:"/spec/replicas",value:$count}] end')
installed=$(kube patch deployment "$primary" --type json -p "$patch" -o json)
if [ -n "$asset_profile" ]; then
  jq --argjson previous "$original_template" '
    [{op:"test",path:"/metadata/uid",value:.metadata.uid},
     {op:"test",path:"/metadata/generation",value:.metadata.generation},
     {op:"replace",path:"/spec/template",value:$previous}]' <<< "$installed" > "$RUNNER_TEMP/control-rollback.json"
fi
kube rollout status "deployment/$primary" --timeout=5m
if [ -n "$asset_profile" ]; then
  kube get pods -l "$(selector_labels "$primary_selector")" -o json | jq -e \
    --arg name "$primary" --arg digest "$ASSET_TARGET_DIGEST" --argjson count "$replicas" '
    [.items[] | select(.metadata.deletionTimestamp==null)] |
    length==$count and all(.[];
      any(.spec.containers[]; .name==$name and .resources.limits.memory=="1Gi"
        and .readinessProbe.httpGet.path=="/readyz/catalog-update-enforced") and
      any(.status.containerStatuses[]; .name==$name and .ready and (.imageID|endswith("@"+$digest))))' >/dev/null
fi

switch_service "$takeover_selector" "$primary_selector"
if ! wait_for_guarded_endpoints "$(selector_labels "$primary_selector")"; then
  switch_service "$primary_selector" "$takeover_selector"
  wait_for_guarded_endpoints "$(selector_labels "$takeover_selector")"
  exit 1
fi
kube delete deployment "$takeover" --wait=false >/dev/null
printf '%s\n' 'Guarded Control serves HTTP and Assistant mTLS; original unguarded pods were drained before rollout.'
