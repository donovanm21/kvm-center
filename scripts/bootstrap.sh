#!/usr/bin/env bash
# bootstrap.sh — Operational launcher for KVM Center.
# Manages: server, stack, deploy, and agent installation.
#
# Usage: ./scripts/bootstrap.sh [--server | --stack | --deploy | --deploy-agent]
#
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_DIR"

usage() {
  cat <<EOF
KVM Center bootstrap

Usage: $0 <mode> [options]

Modes:
  --interactive     First-boot installer — prompts for Mongo creds, cluster
                    domain, etc., writes .env (0600), then runs --deploy
  --server          Run the server locally (go run)
  --agent           Run the agent locally (go run, for testing)
  --stack           Build and start the full Docker stack
  --deploy          Pull latest git, rebuild Docker stack, push agent updates
  --update-agents   Push the latest agent binary to every known hypervisor
  --logs            Tail Docker stack logs
  --status          Show Docker container status
  --stop            Stop Docker stack
  --restore         Restore from a backup tarball. Usage:
                      bootstrap.sh --restore <path/to/backup.tgz>
  --deploy-agent    Interactive: build agent binaries and guide installation

Options for --server:
  --addr  <addr>    HTTPS listen address (default: :8190)
  --data  <path>    Data file path (default: ./data.json)

Options for --agent:
  --server-url <u>  Control plane URL (default: https://localhost:8190)
  --port <port>     Command port (default: 8081)

EOF
  exit 1
}

[[ $# -eq 0 ]] && usage

# post_deploy_cleanup reclaims disk that accumulates across repeated
# docker compose builds on the deploy host. Each rebuild leaves the
# old kvm-center-server image dangling (same tag, new SHA) plus ~1–2
# GB of BuildKit layer cache. Without a cleanup step these add up —
# the deploy host ran out of disk once at 91% used, which is how we
# noticed. Keep two hard invariants:
#   1. Never touch running containers or their images. `image prune`
#      without `-a` removes ONLY dangling (untagged) layers.
#   2. Keep 7 days of BuildKit cache so back-to-back redeploys stay
#      fast. Older entries are the ones that balloon.
# Skipped if `docker` isn't on PATH (e.g. when --stack is invoked
# from an unprivileged shell on a dev workstation).
post_deploy_cleanup() {
  if ! command -v docker >/dev/null 2>&1; then
    return 0
  fi
  echo "Post-deploy cleanup: pruning dangling images + build cache >7d…"
  docker image prune -f 2>&1 | tail -1 || true
  docker builder prune -f --filter "until=168h" 2>&1 | tail -1 || true
}

# volume_name prints the real name of a volume of docker-compose.yml. Compose
# needs a password to be set, but does not use it here, and .env may not exist.
volume_name() {
  KVM_MONGO_PASSWORD=unused docker compose config --format json |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["volumes"][sys.argv[1]]["name"])' "$1"
}

# mongo_volume prints the name of the database volume if there is one.
mongo_volume() {
  local name
  command -v docker >/dev/null 2>&1 || return 0
  name=$(volume_name kvm-center-mongo-data 2>/dev/null) || name=kvm-center_kvm-center-mongo-data
  if docker volume inspect "$name" >/dev/null 2>&1; then echo "$name"; fi
}

MODE="$1"; shift

case "$MODE" in

  --server)
    ADDR=":8190"; DATA="$REPO_DIR/data.json"
    while [[ $# -gt 0 ]]; do
      [[ $# -ge 2 ]] || { echo "missing value for $1" >&2; exit 1; }
      case "$1" in --addr) ADDR="$2";; --data) DATA="$2";; *) echo "unknown option: $1" >&2; exit 1;; esac
      shift 2
    done
    echo "Starting KVM Center server on $ADDR..."
    KVM_CENTER_TLS_ADDR="$ADDR" KVM_CENTER_DATA="$DATA" go run ./server
    ;;

  --agent)
    SERVER="https://localhost:8190"; PORT="8081"
    while [[ $# -gt 0 ]]; do
      [[ $# -ge 2 ]] || { echo "missing value for $1" >&2; exit 1; }
      case "$1" in --server-url) SERVER="$2";; --port) PORT="$2";; *) echo "unknown option: $1" >&2; exit 1;; esac
      shift 2
    done
    echo "Starting KVM Center agent → $SERVER..."
    go run ./agent -server "$SERVER" -port "$PORT"
    ;;

  --stack)
    echo "Building and starting KVM Center stack..."
    # Pass the current commit SHA as a build arg so the Dockerfile's
    # test + build stages pick up a fresh layer on every new commit.
    # Without this, BuildKit can reuse a stale `go test ./...` layer
    # from a prior state and report green even when the current source
    # has broken tests — we hit this on v5.13.1. Commit SHA is already
    # HEAD at this point because --deploy did a `git reset --hard`.
    GIT_SHA=$(git rev-parse HEAD)
    docker compose build --build-arg GIT_SHA="$GIT_SHA"
    docker compose up -d
    post_deploy_cleanup
    echo ""
    IP=$(hostname -I 2>/dev/null | awk '{print $1}' || true)
    echo "  Web UI → https://${IP:-localhost}:8190"
    echo "  API    → https://${IP:-localhost}:8190/api"
    ;;

  --interactive)
    # v5.20: first-boot installer. Every prompt has a safe default so
    # the operator can mash Enter and still end up with a working
    # stack; the web wizard (Settings → General + the /setup redirect)
    # handles the rest. .env is written with 0600 and gitignored, so
    # secrets never reach the repo.
    echo "=== kvm-center interactive installer ==="

    # Prefer whiptail if available (RHEL/Rocky/Debian ship it) for
    # dialog-style prompts; fall back to plain `read` so the script
    # still works on a minimal container.
    HAVE_WHIPTAIL=0
    if command -v whiptail >/dev/null 2>&1; then HAVE_WHIPTAIL=1; fi

    prompt() {
      # $1 = title, $2 = message, $3 = default, sets REPLY
      local title="$1" msg="$2" def="$3"
      if [[ $HAVE_WHIPTAIL -eq 1 ]]; then
        REPLY=$(whiptail --title "$title" --inputbox "$msg" 10 70 "$def" 3>&1 1>&2 2>&3) || return 1
      else
        read -rp "$msg [$def]: " REPLY
        REPLY="${REPLY:-$def}"
      fi
    }
    # Only characters that stay the same in .env and in the address of the
    # database, where the server could not start with an @ or a slash.
    prompt_mongo() {
      # $1 = message, $2 = default, sets REPLY
      local LC_ALL=C msg="$1"
      while true; do
        prompt "MongoDB" "$msg" "$2" || return 1
        [[ "$REPLY" =~ ^[A-Za-z0-9._~-]*$ ]] && return 0
        msg="Only letters, digits and . _ ~ - are possible. $1"
      done
    }
    ask_yesno() {
      local title="$1" msg="$2"
      if [[ $HAVE_WHIPTAIL -eq 1 ]]; then
        whiptail --title "$title" --yesno "$msg" 10 70
        return $?
      else
        read -rp "$msg [y/N]: " a
        [[ "$a" == "y" || "$a" == "Y" ]]
      fi
    }
    # menu title msg tag1 label1 tag2 label2 ... — sets REPLY to the picked tag
    menu() {
      local title="$1" msg="$2"; shift 2
      if [[ $HAVE_WHIPTAIL -eq 1 ]]; then
        REPLY=$(whiptail --title "$title" --menu "$msg" 18 78 8 "$@" 3>&1 1>&2 2>&3) || return 1
      else
        echo "$msg"
        local items=("$@") i=1
        local tags=()
        while [[ $# -gt 0 ]]; do
          tags+=("$1")
          echo "  $i) $2"
          shift 2
          i=$((i + 1))
        done
        read -rp "Pick 1-${#tags[@]}: " n
        [[ "$n" =~ ^[0-9]+$ ]] && (( n >= 1 && n <= ${#tags[@]} )) || return 1
        REPLY="${tags[$((n - 1))]}"
      fi
    }

    # Detect what's already on disk so a re-run doesn't silently clobber
    # a working install. Three outcomes the operator gets to pick from:
    #   * keep      — preserve .env + Mongo volume, just redeploy code
    #   * reconfig  — regenerate .env (new Mongo password → WILL lock
    #                 you out of the existing Mongo volume; we warn)
    #   * fresh     — nuke containers + named volumes + .env, start over
    HAS_ENV=0; [[ -f .env ]] && HAS_ENV=1
    HAS_MONGO=0
    MONGO_VOL=$(mongo_volume)
    [[ -z "$MONGO_VOL" ]] || HAS_MONGO=1
    STACK_UP=0
    if command -v docker >/dev/null 2>&1; then
      docker inspect kvm-center-server >/dev/null 2>&1 && STACK_UP=1
    fi

    if [[ $HAS_ENV -eq 1 || $HAS_MONGO -eq 1 || $STACK_UP -eq 1 ]]; then
      echo "Detected existing install: .env=$HAS_ENV, mongo-volume=$HAS_MONGO, stack-running=$STACK_UP"
      menu "kvm-center — existing install" \
           "This host already has kvm-center state. What should I do?" \
           "keep"     "Keep everything and run --deploy (safest, no data loss)" \
           "reconfig" "Regenerate .env — NEW Mongo password (locks out the existing volume)" \
           "fresh"    "Wipe containers + volumes + .env and start over (destroys ALL data)" \
           "cancel"   "Cancel — don't touch anything" \
        || { echo "aborted"; exit 1; }

      case "$REPLY" in
        keep)
          "$REPO_DIR/scripts/bootstrap.sh" --deploy
          exit $?
          ;;
        reconfig)
          if ! ask_yesno "kvm-center" \
               "Regenerating .env will set a NEW Mongo password. The existing Mongo volume was initialised with the OLD one and WILL NOT authenticate — you'll lose all state in Mongo (VMs, snapshots, audit, users). Continue?"; then
            echo "Cancelled."
            exit 0
          fi
          if [[ $HAS_ENV -eq 1 ]]; then
            cp .env ".env.bak.$(date +%s)"
            echo "Backed up existing .env to .env.bak.$(date +%s)."
          fi
          # Stop the stack so the next --deploy starts clean against
          # the fresh Mongo volume we're about to wipe.
          if [[ $STACK_UP -eq 1 || $HAS_MONGO -eq 1 ]]; then KVM_MONGO_PASSWORD=unused docker compose down; fi
          if [[ $HAS_MONGO -eq 1 ]]; then
            docker volume rm -f "$MONGO_VOL" >/dev/null || { echo "ERROR: could not remove the database volume $MONGO_VOL; .env is unchanged." >&2; exit 1; }
          fi
          # Fall through to the prompts below.
          ;;
        fresh)
          if ! ask_yesno "kvm-center — DESTRUCTIVE" \
               "This will:
  • docker compose down -v (removes ALL kvm-center containers and volumes)
  • delete .env and any .env.bak.* files
  • drop the locally generated TLS material

VM / hypervisor data on your hypervisors is NOT touched. Proceed?"; then
            echo "Cancelled."
            exit 0
          fi
          KVM_MONGO_PASSWORD=unused docker compose down -v 2>&1 | grep -vE '^\s*$' || true
          # docker compose down -v handles named volumes declared in
          # docker-compose.yml; be explicit about kvm-center-tls and
          # -data in case they were created under a different project
          # name on a previous deploy.
          for v in kvm-center_kvm-center-mongo-data kvm-center_kvm-center-data kvm-center_kvm-center-tls; do
            docker volume rm -f "$v" >/dev/null 2>&1 || true
          done
          if [[ -n "$(mongo_volume)" ]]; then
            echo "ERROR: could not remove the database volume $(mongo_volume); .env is unchanged." >&2
            exit 1
          fi
          rm -f .env .env.bak.*
          echo "Clean slate. Proceeding with fresh install…"
          ;;
        cancel)
          echo "Cancelled."
          exit 0
          ;;
      esac
    fi

    prompt_mongo "MongoDB username" "kvmcenter" || { echo aborted; exit 1; }
    MONGO_USER="$REPLY"

    prompt_mongo "MongoDB password (empty = auto-generate)" "" || { echo aborted; exit 1; }
    MONGO_PW="$REPLY"
    if [[ -z "$MONGO_PW" ]]; then
      MONGO_PW=$(openssl rand -base64 33 | tr -d '=+/' | head -c 40)
      echo "Generated a 40-char Mongo password (stored in .env mode 0600)."
    fi

    prompt "Cluster" "Cluster DNS domain (used as a hypervisor cert SAN)" "cluster.local" || { echo aborted; exit 1; }
    CLUSTER_DOMAIN="$REPLY"

    # HTTPS port threads into docker-compose's host-side mapping plus
    # the Public URL default below. Internal container port stays 8190,
    # so agents/SPA code keep working regardless of what the operator
    # exposes on the host.
    prompt "Port" "HTTPS port on the host (container stays on 8190)" "8190" || { echo aborted; exit 1; }
    HTTPS_PORT="${REPLY:-8190}"

    # Public URL threads into every install snippet on the Deployment
    # page and webhook deep links. Blank is safe — the SPA falls back
    # to window.location. Admins can set/change this later in Settings.
    # Discover a LAN IP across platforms. hostname -I is Linux-only
    # and a bare hostname often resolves to a useless machine name
    # (MacBook-Foo.local), so we try a few concrete sources instead.
    HOST_IP=""
    if out=$(hostname -I 2>/dev/null); then HOST_IP=$(echo "$out" | awk '{print $1}'); fi
    if [[ -z "$HOST_IP" ]] && command -v ip >/dev/null 2>&1; then
      HOST_IP=$(ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") print $(i+1)}' | head -1)
    fi
    if [[ -z "$HOST_IP" ]] && command -v ipconfig >/dev/null 2>&1; then
      HOST_IP=$(ipconfig getifaddr en0 2>/dev/null || ipconfig getifaddr en1 2>/dev/null || true)
    fi
    prompt "Public URL" "Canonical URL clients use to reach this server (blank to skip)" "${HOST_IP:+https://${HOST_IP}:${HTTPS_PORT}}" || { echo aborted; exit 1; }
    PUBLIC_URL="$REPLY"

    umask 077
    {
      echo "# Auto-generated by scripts/bootstrap.sh --interactive on $(date -u +%Y-%m-%dT%H:%M:%SZ)."
      echo "# Kept out of git via .gitignore. Back up off-host for disaster recovery."
      echo "KVM_MONGO_USER=${MONGO_USER}"
      echo "KVM_MONGO_PASSWORD=${MONGO_PW}"
      echo "KVM_CENTER_CLUSTER_DOMAIN=${CLUSTER_DOMAIN}"
      [[ "$HTTPS_PORT" != "8190" ]] && echo "KVM_CENTER_HTTPS_PORT=${HTTPS_PORT}"
      [[ -n "$PUBLIC_URL" ]] && echo "KVM_CENTER_PUBLIC_URL=${PUBLIC_URL}"
    } > .env
    chmod 0600 .env
    # Clear the captured password from the shell env so it doesn't
    # leak into process listings or later `env` dumps.
    unset MONGO_PW REPLY
    echo "Wrote .env (0600)."

    if ask_yesno "kvm-center" "Build and deploy the stack now?"; then
      "$REPO_DIR/scripts/bootstrap.sh" --deploy
      echo
      # Completion URL: PUBLIC_URL (operator configured) > discovered LAN IP > localhost.
      # We deliberately skip the hostname/FQDN fallback — machine names
      # like "MacBook-Foo" aren't useful as reachable URLs.
      if [[ -n "$PUBLIC_URL" ]]; then
        OPEN_URL="$PUBLIC_URL"
      elif [[ -n "$HOST_IP" ]]; then
        OPEN_URL="https://${HOST_IP}:${HTTPS_PORT}"
      else
        OPEN_URL="https://localhost:${HTTPS_PORT}"
      fi
      echo "=============================================================="
      echo "  kvm-center is up. Open ${OPEN_URL}/"
      echo "  On first load you'll create the admin account and step"
      echo "  through the setup wizard — every step is skippable."
      echo "=============================================================="
    else
      echo "Skipping deploy. Re-run: ./scripts/bootstrap.sh --deploy"
    fi
    ;;

  --deploy)
    echo "Pulling latest changes and redeploying..."
    git fetch origin
    git reset --hard origin/main
    # v5.1+: compose requires KVM_MONGO_PASSWORD in .env. Generate a
    # strong random password on first run so the operator never has to
    # think about it. Subsequent runs leave the file alone — Mongo's
    # volume holds the user that was created against this password,
    # and rotating it requires a separate mongo-side dance.
    if [ ! -f .env ]; then
      # A database accepts only the password it was created with.
      MONGO_VOL=$(mongo_volume)
      if [[ -n "$MONGO_VOL" ]]; then
        cat >&2 <<EOF_ERR
ERROR: there is a database (volume $MONGO_VOL), but no .env with its password.
Put the .env back, from a backup for example. While the database container
exists, it still knows the user and the password:
  docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' kvm-center-mongo | grep MONGO_INITDB
They belong into .env as KVM_MONGO_USER and KVM_MONGO_PASSWORD.
To give up the data and start over: $0 --interactive
EOF_ERR
        exit 1
      fi
      echo "First-time deploy: generating .env with a fresh Mongo password…"
      pw=$(openssl rand -base64 33 | tr -d '=+/' | head -c 40)
      (umask 077; : > .env)
      cat > .env <<EOF_ENV
# Auto-generated by scripts/bootstrap.sh on first --deploy.
# Rotating requires updating the Mongo user via mongosh, then this file.
KVM_MONGO_USER=kvmcenter
KVM_MONGO_PASSWORD=${pw}
EOF_ENV
      chmod 0600 .env
      echo "Wrote .env (0600). Keep this file safe and off-host for disaster recovery."
    fi
    # Pass the current commit SHA as a build arg so the Dockerfile's
    # test + build stages pick up a fresh layer on every new commit.
    # Without this, BuildKit can reuse a stale `go test ./...` layer
    # from a prior state and report green even when the current source
    # has broken tests — we hit this on v5.13.1. Commit SHA is already
    # HEAD at this point because --deploy did a `git reset --hard`.
    GIT_SHA=$(git rev-parse HEAD)
    docker compose build --build-arg GIT_SHA="$GIT_SHA"
    docker compose up -d
    post_deploy_cleanup
    echo "Stack deployed. Pushing fresh agent binary to each hypervisor…"
    "$REPO_DIR/scripts/bootstrap.sh" --update-agents || \
      echo "WARN: agent push had errors — run './scripts/bootstrap.sh --update-agents' manually"
    echo "Deploy complete."
    ;;

  --update-agents)
    # Roll the latest agent binary out to every host the server knows
    # about. Host discovery order:
    #   1. KVM_HVNODE_IPS env (space-separated)
    #   2. data.json inside the kvm-center-server container (no auth needed)
    #   3. /api/hosts (requires the server to allow unauth read; usually fails)
    # SSH auth: passwordless preferred, or sshpass + KVM_HVNODE_SSH_PASS.
    # Default derives the docker host's primary LAN IP so the curl
    # inside update-agent.sh (which runs on each hvnode) can reach
    # back to this server. `localhost` resolved to the hvnode itself,
    # which is always wrong — bit us on every --deploy until v5.29.0.
    if [[ -z "${KVM_CENTER_BUILD_URL:-}" ]]; then
      LAN_IP=$(hostname -I 2>/dev/null | awk '{print $1}')
      if [[ -z "$LAN_IP" ]]; then
        LAN_IP=$(ip -4 -o route get 1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if ($i=="src") print $(i+1)}')
      fi
      if [[ -z "$LAN_IP" ]]; then
        echo "WARN: could not derive LAN IP for agent downloads; defaulting to localhost (will fail on remote hvnodes). Set KVM_CENTER_BUILD_URL." >&2
        LAN_IP="localhost"
      fi
      # v5.32.0: TLS port is now the only path; plain HTTP :8090 is
      # retired. update-agent.sh uses curl -k to tolerate the server's
      # self-signed cert.
      HTTPS_PORT=$(sed -n 's/^KVM_CENTER_HTTPS_PORT=//p' .env 2>/dev/null | tail -1 || true)
      BUILD_URL="https://${LAN_IP}:${HTTPS_PORT:-8190}/downloads"
    else
      BUILD_URL="$KVM_CENTER_BUILD_URL"
    fi
    SSH_USER="${KVM_HVNODE_SSH_USER:-root}"
    if ! command -v curl >/dev/null 2>&1; then
      echo "ERROR: --update-agents needs curl" >&2
      exit 1
    fi
    HOSTS=""
    if [[ -n "${KVM_HVNODE_IPS:-}" ]]; then
      HOSTS="$KVM_HVNODE_IPS"
    elif command -v docker >/dev/null 2>&1; then
      # v5.3+: prefer Mongo (primary backend since v5.1). mongosh runs
      # inside the mongo container and picks up the root creds from
      # /opt/kvm-center/.env. Falls back to data.json for rollback cases
      # where Mongo is temporarily disabled.
      if docker inspect kvm-center-mongo >/dev/null 2>&1 && [[ -f /opt/kvm-center/.env ]]; then
        mongo_pw=$(grep '^KVM_MONGO_PASSWORD=' /opt/kvm-center/.env | cut -d= -f2-)
        mongo_user=$(grep '^KVM_MONGO_USER=' /opt/kvm-center/.env | cut -d= -f2-)
        mongo_user=${mongo_user:-kvmcenter}
        if [[ -n "$mongo_pw" ]]; then
          HOSTS=$(docker exec kvm-center-mongo mongosh --quiet -u "$mongo_user" -p "$mongo_pw" \
            --authenticationDatabase admin kvm-center \
            --eval 'db.hosts.find({}, {ip: 1, _id: 0}).toArray().map(h => h.ip).join(" ")' \
            2>/dev/null || true)
        fi
      fi
      if [[ -z "$HOSTS" ]] && command -v jq >/dev/null 2>&1 && \
         docker inspect kvm-center-server >/dev/null 2>&1; then
        HOSTS=$(docker exec kvm-center-server cat /var/lib/kvm-center/data.json 2>/dev/null \
                | jq -r '.hosts[].ip' 2>/dev/null || true)
      fi
    fi
    if [[ -z "$HOSTS" ]] && command -v jq >/dev/null 2>&1; then
      SERVER_API="${KVM_CENTER_API:-https://localhost:8190}"
      HOSTS=$(curl -fsSk "$SERVER_API/api/hosts" 2>/dev/null | jq -r '.[].ip' 2>/dev/null || true)
    fi
    if [[ -z "$HOSTS" ]]; then
      echo "No hosts to update. Set KVM_HVNODE_IPS=\"ip1 ip2 …\" or run from the docker host." >&2
      exit 0
    fi
    # v5.29.1: before restarting an agent, confirm it isn't mid-migration.
    # A restart mid-scp orphans the transfer + strands the server record
    # as "running" forever because no terminal signal ever arrives — the
    # v5.29.0 deploy hit exactly that case (VM2, hv03→hv02).
    SSH_PROBE_OPTS=(-o StrictHostKeyChecking=no -o ConnectTimeout=8)
    ssh_probe() {
      local _ip="$1" _cmd="$2"
      if [[ -n "${KVM_HVNODE_SSH_PASS:-}" ]] && command -v sshpass >/dev/null 2>&1; then
        sshpass -p "$KVM_HVNODE_SSH_PASS" ssh "${SSH_PROBE_OPTS[@]}" "$SSH_USER@$_ip" "$_cmd"
      else
        ssh "${SSH_PROBE_OPTS[@]}" "$SSH_USER@$_ip" "$_cmd"
      fi
    }
    FORCE="${KVM_CENTER_AGENT_UPDATE_FORCE:-0}"
    FAILED=()
    for ip in $HOSTS; do
      echo "── $ip ───────────────────────────"
      active=$(ssh_probe "$ip" 'port=$(systemctl show -p ExecStart --value kvm-center-agent 2>/dev/null | sed -nE "s/.*[[:space:]]--?port[[:space:]=]([0-9]+).*/\1/p"); curl -fsS "http://localhost:${port:-8081}/migrate-status" 2>/dev/null | grep -oE "\"active\":[[:space:]]*true" || true') || {
        echo "  ✕ failed on $ip: no SSH connection"
        FAILED+=("$ip")
        continue
      }
      if [[ -n "$active" && "$FORCE" != "1" ]]; then
        echo "  ⚠ agent reports an active migration; skipping update. Re-run with KVM_CENTER_AGENT_UPDATE_FORCE=1 to override (NOT recommended — will orphan the transfer)."
        continue
      fi
      # The server's own certificate is self-signed by default, hence -k and
      # --insecure. update-agent.sh keeps the binary it replaced and does not
      # start while an older one is there. Set that aside once the agent runs.
      SSH_CMD=(ssh "${SSH_PROBE_OPTS[@]}" "$SSH_USER@$ip"
        "f=\$(mktemp) || exit 1; trap 'rm -f \"\$f\"' EXIT; curl -fsSLk -o \"\$f\" ${BUILD_URL}/update-agent.sh || exit 1; if systemctl is-active --quiet kvm-center-agent; then [ ! -e /opt/kvm-center/kvm-center-agent.previous ] || mv -f /opt/kvm-center/kvm-center-agent.previous /opt/kvm-center/kvm-center-agent.previous.old; fi; bash \"\$f\" --from ${BUILD_URL} --insecure")
      if [[ -n "${KVM_HVNODE_SSH_PASS:-}" ]] && command -v sshpass >/dev/null 2>&1; then
        sshpass -p "$KVM_HVNODE_SSH_PASS" "${SSH_CMD[@]}" || { echo "  ✕ failed on $ip"; FAILED+=("$ip"); }
      else
        "${SSH_CMD[@]}" || { echo "  ✕ failed on $ip"; FAILED+=("$ip"); }
      fi
    done
    if [[ ${#FAILED[@]} -gt 0 ]]; then
      echo "Not updated: ${FAILED[*]}" >&2
      [[ -n "${KVM_HVNODE_SSH_PASS:-}" ]] || echo "Set KVM_HVNODE_SSH_PASS if these hosts need a password." >&2
      exit 1
    fi
    ;;

  --logs)
    docker compose logs -f
    ;;

  --status)
    docker compose ps
    ;;

  --stop)
    docker compose down
    ;;

  --restore)
    # Restore the control plane from a backup tarball produced by
    # GET /api/admin/backup (v5.32.20+). Tarball layout:
    #   manifest.json        — checksums + provenance
    #   store.json           — full persistData dump
    #   tls/server.crt       — server TLS leaf
    #   tls/server.key
    #   ca/ca.crt            — cluster CA
    #   ca/ca.key
    #   ca/grant-signer.*    — migration grant signer key material
    #
    # Flow: stop the stack, unpack into a staging dir, verify every
    # checksum in manifest.json matches, copy the files into the
    # server's on-disk volumes, and leave the operator to start the
    # stack. Mongo is not touched — on next boot the server will
    # migrate store.json → Mongo if Mongo is empty; otherwise the
    # operator should drop the Mongo DB first if they want to force
    # the rehydration.
    #
    # Tier S #11, v5.32.20.
    BACKUP_TAR="${1:-}"
    if [[ -z "$BACKUP_TAR" ]]; then
      echo "Usage: $0 --restore <path/to/backup.tgz>" >&2
      exit 1
    fi
    if [[ ! -f "$BACKUP_TAR" ]]; then
      echo "restore: backup file not found: $BACKUP_TAR" >&2
      exit 1
    fi
    STAGE="$(mktemp -d)"
    # shellcheck disable=SC2064
    trap "rm -rf '$STAGE'" EXIT
    echo "==> unpacking $BACKUP_TAR to $STAGE"
    tar xzf "$BACKUP_TAR" -C "$STAGE"
    if [[ ! -f "$STAGE/manifest.json" ]]; then
      echo "restore: manifest.json missing — is this a v5.32.20+ backup?" >&2
      exit 1
    fi
    echo "==> verifying checksums"
    # Extract the files block from manifest.json and recompute SHA-256
    # for each entry. Bail on any mismatch.
    python3 - <<PYEOF "$STAGE"
import json, hashlib, sys, os
stage = sys.argv[1]
with open(os.path.join(stage, "manifest.json")) as f:
    m = json.load(f)
files = m.get("files", {})
missing, bad = [], []
for rel, want in files.items():
    path = os.path.join(stage, rel)
    if not os.path.exists(path):
        missing.append(rel); continue
    got = hashlib.sha256(open(path, "rb").read()).hexdigest()
    if got != want:
        bad.append((rel, want, got))
if missing or bad:
    print("manifest verification failed:", file=sys.stderr)
    for r in missing: print("  missing:", r, file=sys.stderr)
    for r, w, g in bad: print(f"  checksum: {r}  want={w[:12]}… got={g[:12]}…", file=sys.stderr)
    sys.exit(1)
print(f"  OK — {len(files)} files verified")
PYEOF
    echo "==> stopping stack"
    KVM_MONGO_PASSWORD=unused docker compose down
    # The server reads from the named volume `kvm-center-data` (mounted at
    # /var/lib/kvm-center inside the container), NOT from the host's
    # /var/lib/kvm-center. v5.49.x and earlier wrote to the host path —
    # that path is read by no-one and the restore looked successful while
    # changing nothing. Restore now stages files into a one-shot helper
    # container that mounts the actual volume.
    DATA_VOL=$(volume_name kvm-center-data)
    TLS_VOL=$(volume_name kvm-center-tls)
    MONGO_VOL=$(volume_name kvm-center-mongo-data)
    for v in "$DATA_VOL" "$TLS_VOL"; do
      if ! docker volume inspect "$v" >/dev/null 2>&1; then
        echo "==> creating $v (fresh restore target)"
        docker volume create "$v" >/dev/null
      fi
    done
    echo "==> restoring into volumes $DATA_VOL and $TLS_VOL"
    # Mount STAGE read-only at /restore and the volumes read-write at /target, as
    # in docker-compose.yml, then copy each piece in. Permissions match what the server expects.
    docker run --rm \
      -v "$STAGE:/restore:ro" \
      -v "$DATA_VOL:/target" \
      -v "$TLS_VOL:/target/tls" \
      alpine:3.24 sh -c '
        set -e
        mkdir -p /target/tls /target/ca
        if [ -d /restore/tls ]; then
          echo "  restoring TLS material"
          cp -a /restore/tls/. /target/tls/
          chmod 0600 /target/tls/*.key 2>/dev/null || true
        fi
        if [ -d /restore/ca ]; then
          echo "  restoring CA + grant-signer"
          cp -a /restore/ca/. /target/ca/
          chmod 0600 /target/ca/*.key  2>/dev/null || true
          chmod 0600 /target/ca/*.seed 2>/dev/null || true
        fi
        if [ -f /restore/store.json ]; then
          echo "  restoring store.json -> data.json"
          cp /restore/store.json /target/data.json
          chmod 0600 /target/data.json
        fi
      '
    echo ""
    echo "Restore complete. Next steps:"
    echo "  1. The server imports the restored store only into an empty"
    echo "     database. If there is one already, save it and remove it:"
    echo "       docker run --rm -v $MONGO_VOL:/from:ro -v \"\$PWD:/to\" alpine:3.24 \\"
    echo "         sh -c 'umask 077; tar czf /to/mongo-before-restore.tgz -C /from .'"
    echo "       docker volume rm $MONGO_VOL"
    echo "  2. Start the stack:"
    echo "       $0 --deploy"
    echo "  3. Watch the server logs for a clean startup + cert load."
    ;;

  --deploy-agent)
    echo "=== KVM Center Agent Deployment ==="
    echo "Building agent binaries..."
    mkdir -p dist
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o dist/kvm-center-agent-amd64 ./agent
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64  go build -ldflags="-s -w" -o dist/kvm-center-agent-arm64  ./agent
    cp scripts/install.sh dist/

    echo ""
    echo "Binaries ready in dist/"
    echo ""
    echo "On each hypervisor, run:"
    echo "  scp dist/kvm-center-agent-amd64 dist/install.sh root@<hypervisor>:/tmp/"
    echo "  ssh root@<hypervisor> 'chmod +x /tmp/kvm-center-agent-amd64 /tmp/install.sh && /tmp/install.sh --mode agent --server https://<server-ip>:8190'"
    ;;

  --help|-h)
    usage
    ;;

  *)
    echo "Unknown mode: $MODE"
    usage
    ;;
esac
