#!/usr/bin/env bash
# Rebuild the AWS demo from the checked-out commit in one run. The steps run
# in this order, and the script stops at the first one that fails:
#
#   1. export the commit to a temporary directory
#   2. render both Lambda@Edge configs from the current configuration
#   3. verify the music catalog in its bucket and download its feed
#   4. build and push the service images, tagged with the commit
#   5. build the two Lambda@Edge bundles: the demo site's and the music site's
#   6. terraform apply, with the VM replaced and the new image tag
#   7. forget the old VM's SSH host key and wait for the new VM's SSH
#   8. wait for a trusted certificate on every Caddy hostname
#   9. identity bootstrap, seed both sites, test money, smoke both sites
#
# Steps 3, 4, 5 and 9 run the export's copy of the scripts, so the images, the
# bundle and the seeded demo catalog come from the commit and nothing else: an
# untracked file in the working tree cannot reach them. The music site's
# catalog comes from its bucket, which outlives the VM: step 3 checks every
# clip there against the feed there, and stops the run before anything is
# built or replaced when the bucket does not hold a verified catalog. Filling
# the bucket the first time is a separate sequence (deploy-demo-aws.md). Terraform runs in the
# working tree, where the stack's state, tfvars and keys are; for that reason
# the script refuses a working tree with uncommitted changes, or with
# untracked files under deploy/.
#
# Everything that lives on the VM's root disk is deleted: Postgres, Zitadel,
# TigerBeetle and the dev-mode Vault. Every developer sign-up and every agent
# key the Vault held is gone, and step 8 recreates only the demo's own data.
# DNS, the Elastic IP, CloudFront, the certificate, SES and the IAM users stay,
# so no hostname changes and SES does not have to verify the domain again.
# Caddy's certificates stay too, on their own data volume, so the new VM does
# not request them again from Let's Encrypt.
#
# This is for a demo that the deploy guide (deploy-demo-aws.md) has already
# brought up once: the keys, terraform.tfvars and secrets.auto.tfvars must be
# in place. Log in to the registry first (docker login), and have AWS
# credentials and, if needed, FORA_SSH_IDENTITY_FILE set.
#
# Env:
#   PREFIX     required: the path under the registry, as for
#              build-push-images.sh. The script passes REGISTRY, PREFIX and
#              TAG to Terraform too, so the new VM pulls exactly what was
#              pushed, whatever terraform.tfvars says.
#   REGISTRY   default registry.gitlab.com
#   TAG        image tag, default demo-<commit>
#   STACK_DIR  default the demo stack
#   GOOGLE_CLIENT_ID / GOOGLE_CLIENT_SECRET
#              passed to bootstrap-identity.sh; omit both for local sign-in
#              only
#   WAIT_SECONDS  how long to wait for the new VM's SSH (default 300)
#   TLS_WAIT_SECONDS
#              how long to wait for trusted HTTPS on every Caddy hostname
#              (default 300)
#
# Arguments are passed to terraform apply, e.g. -auto-approve. -var and
# -var-file are refused: the Lambda config is rendered before the apply
# without them, so a value set only there would not reach the bundle. Set
# such values in terraform.tfvars.
#
# Usage:
#   PREFIX=group/project deploy/terraform/scripts/redeploy-demo.sh [terraform apply args...]
set -euo pipefail

SCRIPTS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Absolute, whatever the caller exported: the seed runs from the export of the
# commit, where a relative stack path does not resolve to the keys.
export STACK_DIR="$(cd "${STACK_DIR:-${SCRIPTS}/../stacks/demo-aws}" && pwd)"
. "${SCRIPTS}/lib/staging-env.sh"

export REGISTRY="${REGISTRY:-registry.gitlab.com}"
WAIT_SECONDS="${WAIT_SECONDS:-300}"
TLS_WAIT_SECONDS="${TLS_WAIT_SECONDS:-300}"
VM_RESOURCE="module.vm.aws_instance.this"
# Where build-lambda-edge.sh writes the bundle, under the tree it runs in.
# It always writes this one file, so each bundle is copied away before the
# next one is built.
LAMBDA_ZIP="src/edge/dist/lambda-edge.zip"
# The music site's seed: its display name, and the entries per submission its
# feed is pushed in. Its records carry three offers, each with its own copy of
# the license, so the protocol's 256 per submission measure 1.28 MB, over the
# Exchange's 1 MiB request limit (fora-ingest --check); 128 measure 0.65 MB.
MUSIC_PUBLISHER_NAME="Music sample catalog (demo)"
MUSIC_INGEST_BATCH=128
AI_BOT_UA="GPTBot/1.0 (+https://openai.com/gptbot)"

[ -n "${PREFIX:-}" ] || { echo "PREFIX is required (path under the registry, e.g. PREFIX=group/project)" >&2; exit 2; }
export PREFIX
for arg in "$@"; do
    case "${arg}" in
        -var | -var[=-]* | --var | --var[=-]*)
            echo "${arg}: set Terraform variables in terraform.tfvars; the Lambda config is rendered without the script's arguments" >&2
            exit 2
            ;;
    esac
done

git -C "${REPO_ROOT}" diff --quiet HEAD \
    || { echo "the working tree has uncommitted changes; commit or stash them, the image tag must name what is deployed" >&2; exit 2; }
untracked="$(git -C "${REPO_ROOT}" ls-files --others --exclude-standard -- deploy)"
[ -z "${untracked}" ] \
    || { printf 'untracked files under deploy/, which Terraform may read:\n%s\n' "${untracked}" >&2; exit 2; }
TAG="${TAG:-demo-$(git -C "${REPO_ROOT}" rev-parse --short=12 HEAD)}"

echo "== 1. export the commit =="
src="$(mktemp -d)"
trap 'rm -rf "${src}"' EXIT
git -C "${REPO_ROOT}" archive HEAD | tar -x -C "${src}"
# The scripts run from the export, and bootstrap-identity.sh uploads only the
# files git tracks. An index over the export lists exactly what the archive
# holds: every file in it is tracked at HEAD, so -f also adds the ones a
# .gitignore pattern would skip.
git -C "${src}" init -q && git -C "${src}" add -A -f
SRC_SCRIPTS="${src}/deploy/terraform/scripts"

echo "== 2. render the Lambda@Edge configs =="
tf_vars=(-var="image_registry=${REGISTRY}" -var="image_prefix=${PREFIX}" -var="image_tag=${TAG}")
# Evaluated from the configuration and tfvars as they are now, not read from
# the state of the last apply, which predates any change to them. The
# expression is the lambda_edge_config output's; base64 keeps the value free
# of the quoting terraform console adds to strings. The console may print
# warnings on stdout before the value, so only the last line is the value.
#
# The values read here do not depend on deploy_edge, so the console runs with
# it off. That leaves the edge module out of the evaluation, whose check that
# the bundle exists would otherwise report an error on a checkout where step 4
# has not built the bundle yet. The apply below keeps the configured value.
tf_eval() { echo "$1" | terraform -chdir="${STACK_DIR}" console -no-color "${tf_vars[@]}" -var=deploy_edge=false | tail -n 1; }
tf_eval 'base64encode(jsonencode(local.lambda_edge_config))' | tr -d '"' | base64 -d > "${STACK_DIR}/lambda-edge-config.json"
# The publisher hostname the function fronts, which the bundle's index.mjs
# names; read the same way, because the publisher_hostname output is null
# while deploy_edge is off.
publisher_domain="$(tf_eval 'base64encode(local.publisher_fqdn)' | tr -d '"' | base64 -d)"

# The path the stack deploys the bundle from: the default, or lambda_zip_path
# from tfvars. A relative path is relative to the stack directory.
zip_path="$(tf_eval 'base64encode(local.lambda_zip_path)' | tr -d '"' | base64 -d)"
case "${zip_path}" in /*) ;; *) zip_path="${STACK_DIR}/${zip_path}" ;; esac

# The same three values for the music site's bundle.
tf_eval 'base64encode(jsonencode(local.music_lambda_edge_config))' | tr -d '"' | base64 -d > "${STACK_DIR}/lambda-edge-music-config.json"
music_domain="$(tf_eval 'base64encode(local.music_publisher_fqdn)' | tr -d '"' | base64 -d)"
music_zip_path="$(tf_eval 'base64encode(local.music_lambda_zip_path)' | tr -d '"' | base64 -d)"
case "${music_zip_path}" in /*) ;; *) music_zip_path="${STACK_DIR}/${music_zip_path}" ;; esac

# When the onboarding service is on, its image is rebuilt from this commit
# like the others, if the commit carries the service's source. A tree without
# it cannot build the image, so the stack keeps the onboarding_image its
# variables name.
services=(exchange broker identity publisher)
if [ "$(tf_eval local.onboarding_enabled)" = true ]; then
    # published-ref-allow: whether the export carries the onboarding source decides the rebuild
    if [ -f "${src}/src/onboarding/Dockerfile" ]; then
        services+=(onboarding)
        tf_vars+=(-var="onboarding_image=${REGISTRY}/${PREFIX}/onboarding:${TAG}")
    else
        echo "onboarding is on, but this commit does not carry its source: keeping the onboarding_image the stack's variables name"
    fi
fi

echo "== 3. verify the music catalog in its bucket =="
# The bucket's name is read from the state, where the first-upload sequence's
# targeted apply put it; the stack's output may not be written yet.
music_feed="${src}/music-feed.jsonl"
music_bucket="$(tf_eval 'base64encode(aws_s3_bucket.music_audio.bucket)' | tr -d '"' | base64 -d 2>/dev/null)" || music_bucket=""
if [ -z "${music_bucket}" ] \
    || ! "${PYTHON[@]}" "${SRC_SCRIPTS}/music-catalog-bucket.py" verify --bucket "${music_bucket}" --out "${music_feed}"; then
    cat >&2 <<EOF
the music catalog's bucket ${music_bucket:-(not in the state yet)} does not hold a verified catalog.
Fill it first, from the stack directory (deploy-demo-aws.md, "The music catalog"):
  terraform apply -target=aws_s3_bucket.music_audio -target=aws_s3_bucket_public_access_block.music_audio
  ${SCRIPTS}/music-catalog-bucket.py upload --bucket "\$(terraform output -raw music_audio_bucket)" --feed <feed.jsonl> --clips <clips dir>
then run this script again.
EOF
    exit 2
fi

echo "== 4. build and push ${services[*]} as ${TAG} =="
"${SRC_SCRIPTS}/build-push-images.sh" --tag="${TAG}" "${services[@]}"

echo "== 5. build the Lambda@Edge bundles =="
"${SRC_SCRIPTS}/build-lambda-edge.sh" "${STACK_DIR}/lambda-edge-config.json" "${publisher_domain}"
mkdir -p "$(dirname "${zip_path}")"
cp "${src}/${LAMBDA_ZIP}" "${zip_path}"
"${SRC_SCRIPTS}/build-lambda-edge.sh" "${STACK_DIR}/lambda-edge-music-config.json" "${music_domain}"
mkdir -p "$(dirname "${music_zip_path}")"
cp "${src}/${LAMBDA_ZIP}" "${music_zip_path}"

echo "== 6. terraform apply, replacing the VM =="
terraform -chdir="${STACK_DIR}" apply -replace="${VM_RESOURCE}" "${tf_vars[@]}" "$@"

echo "== 7. wait for the new VM's SSH =="
# The Elastic IP is the same, the host key is new: ssh would refuse the
# changed key, so drop the old entry and accept the new one on first contact.
host="$(tf_out vm_public_ip)"
ssh-keygen -R "${host}" >/dev/null 2>&1 || true # no entry to remove is fine
load_ssh_cmd
waited=0
until ssh -o StrictHostKeyChecking=accept-new -o ConnectTimeout=10 "${SSH_CMD[@]:1}" true 2>/dev/null; do
    if [ "${waited}" -ge "${WAIT_SECONDS}" ]; then
        echo "no SSH to ${host} within ${WAIT_SECONDS}s" >&2
        exit 1
    fi
    sleep 10
    waited=$((waited + 10))
done

echo "== 8. wait for HTTPS on every Caddy hostname =="
# curl checks the certificate against the system trust store, as the agents'
# clients do, and any HTTP status passes: a 502 from a service that is still
# starting still means the certificate is in place. A missing certificate
# stops the run here, with the hostname and Caddy's own ACME error, instead of
# as a Zitadel timeout inside the bootstrap. For a Let's Encrypt rate limit
# that error carries the time after which a retry can work.
deadline=$((SECONDS + TLS_WAIT_SECONDS))
for name in $(tf_out caddy_hostnames); do
    until curl -sS -o /dev/null --max-time 10 "https://${name}/" 2>/dev/null; do
        if [ "${SECONDS}" -ge "${deadline}" ]; then
            echo "no trusted certificate for ${name} within ${TLS_WAIT_SECONDS}s" >&2
            # Read the log first and search it second, so a failed SSH read
            # is reported as such and not as a log without errors.
            if logs="$("${SSH_CMD[@]}" "sudo docker compose -f ${VM_COMPOSE_FILE} logs --no-color caddy" 2>&1)"; then
                errors="$(printf '%s\n' "${logs}" | grep -F "\"${name}\"" | grep -F '"level":"error"' | tail -n 3 || true)"
                echo "Caddy's last errors for ${name}:" >&2
                echo "${errors:-(none)}" >&2
            else
                echo "could not read Caddy's log: ${logs}" >&2
            fi
            exit 1
        fi
        sleep 10
    done
done

echo "== 9. bootstrap, seed, fund, smoke =="
"${SRC_SCRIPTS}/bootstrap-identity.sh"
"${SRC_SCRIPTS}/seed-staging.sh"
# The music site: its own site and payee on the same seat, and the feed step 3
# verified.
PUBLISHER_DOMAIN="${music_domain}" \
PUBLISHER_ID="$(tf_out music_resource_owner_id)" \
PUBLISHER_NAME="${MUSIC_PUBLISHER_NAME}" \
FEED="${music_feed}" \
INGEST_BATCH="${MUSIC_INGEST_BATCH}" \
    "${SRC_SCRIPTS}/seed-staging.sh"
"${SRC_SCRIPTS}/fund-staging-agent.sh"
"${SRC_SCRIPTS}/smoke.sh"

# The music site: its discovery document through its edge, and an unsigned AI
# bot refused on the catalog's first track with the headers that say where to
# negotiate.
# smoke.sh's end-to-end proof reads the demo site's articles, which this site
# does not sell, so it is not run here.
echo "== smoke ${music_domain} =="
code="$(curl -s -o /dev/null -w '%{http_code}' "https://${music_domain}/.well-known/fora.json")"
[ "${code}" = 200 ] || { echo "https://${music_domain}/.well-known/fora.json returned ${code}, wanted 200" >&2; exit 1; }
track="$("${PYTHON[@]}" -c 'import json, sys; print(json.loads(open(sys.argv[1]).readline())["path"])' "${music_feed}")"
headers="$(curl -s -o /dev/null -D - -A "${AI_BOT_UA}" "https://${music_domain}${track}" | tr -d '\r')"
exchange_url="$(tf_out exchange_url)"
for want in "HTTP/[0-9.]* 403" "x-content-rules: https://${music_domain}/.well-known/fora.json" "x-fora-exchange: ${exchange_url}"; do
    grep -qix "${want}.*" <<<"${headers}" \
        || { printf 'the AI-bot fetch of https://%s%s has no "%s":\n%s\n' "${music_domain}" "${track}" "${want}" "${headers}" >&2; exit 1; }
done
echo "music site: fora.json ok (200), AI-bot fetch refused (403) with its fora.json and the Exchange"

echo "demo redeployed at ${TAG}"
