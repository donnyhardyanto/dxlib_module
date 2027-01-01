#!/usr/bin/env bash
# Runs the tests of the tables of module/audit_log and module/general, and of the counter of module/form_number_management,
# against real databases: PostgreSQL, MariaDB, SQL Server and Oracle, each in a throwaway container pinned by digest.
#
#   tools/test-activity-record.sh [go test flags...]      e.g. tools/test-activity-record.sh -race -v
#
# ENGINES names the engines to start (default: postgres mariadb sqlserver oracle). The tests of an engine that is not
# started are skipped. SQL Server publishes amd64 images only: run it on an amd64 host.
# PODMAN_CMD overrides the container command (default: podman on Linux, `agentq podman` on macOS).
# Podman takes a free port of the host for each run, so that two runs can go at once. The containers are removed on exit.
set -euo pipefail

POSTGRES_IMAGE="docker.io/library/postgres:17.12@sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9"
MARIADB_IMAGE="docker.io/library/mariadb:11.4.13@sha256:a8992b5e5404d11e03c54a31d0c1bdea3fd116d283aa6d1a627551f29045309b"
SQLSERVER_IMAGE="mcr.microsoft.com/mssql/server:2022-CU27-GDR2-ubuntu-22.04@sha256:11927f5edc5122658e90b3a80ee36e8aef779310bf771415c1d89271859c73fd"
ORACLE_IMAGE="docker.io/gvenzl/oracle-free:23.26.4-slim-faststart@sha256:cebd977833411a42170777d8e9ccf616a028a2bb137ae96498354ab6c7510268"

cd "$(dirname "${BASH_SOURCE[0]}")/.."

read -r -a engines <<<"${ENGINES:-postgres mariadb sqlserver oracle}"
for e in "${engines[@]}"; do
  case "$e" in
  postgres | mariadb | sqlserver | oracle) ;;
  *)
    echo "test-activity-record: unknown engine '$e' in ENGINES; known: postgres mariadb sqlserver oracle" >&2
    exit 2
    ;;
  esac
done
wanted() { [[ " ${engines[*]} " == *" $1 "* ]]; }

if [[ -z "${PODMAN_CMD:-}" ]]; then
  if [[ "$(uname -s)" == Linux ]]; then PODMAN_CMD=podman; else PODMAN_CMD="agentq podman"; fi
fi
read -r -a podman_cmd <<<"$PODMAN_CMD"
pm() { "${podman_cmd[@]}" "$@"; }

password="Dx1$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')" # letters and digits only: no quoting needed anywhere
name="dxlib-module-activity-$$"

cleanup() {
  for e in "${engines[@]}"; do
    pm rm -f -v "${name}-${e}" >/dev/null 2>&1 || true # -v: the data of the database is a volume without a name
  done
}
trap cleanup EXIT

# wait_for <engine> <command in the container...>: up to five minutes, until the command answers.
wait_for() {
  local engine=$1 i
  shift
  for ((i = 0; i < 600; i++)); do
    if pm exec "${name}-${engine}" "$@" >/dev/null 2>&1; then
      echo "test-activity-record: ${engine} answers"
      return 0
    fi
    sleep 0.5
  done
  echo "test-activity-record: ${engine} (${name}-${engine}) did not answer '$*' within five minutes; its log:" >&2
  pm logs --tail 30 "${name}-${engine}" >&2 || true
  exit 1
}

address() { pm port "${name}-$1" "$2/tcp" | head -n1; }

test_env=("DXLIB_MODULE_TEST_ACTIVITY_PASSWORD=${password}")
if wanted postgres; then
  pm run -d --name "${name}-postgres" -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="$password" "$POSTGRES_IMAGE" >/dev/null
fi
if wanted mariadb; then
  pm run -d --name "${name}-mariadb" -p 127.0.0.1::3306 -e MARIADB_ROOT_PASSWORD="$password" "$MARIADB_IMAGE" >/dev/null
fi
if wanted sqlserver; then
  pm run -d --name "${name}-sqlserver" --platform linux/amd64 -p 127.0.0.1::1433 \
    -e ACCEPT_EULA=Y -e MSSQL_SA_PASSWORD="$password" -e MSSQL_PID=Developer "$SQLSERVER_IMAGE" >/dev/null
fi
if wanted oracle; then
  pm run -d --name "${name}-oracle" -p 127.0.0.1::1521 -e ORACLE_PASSWORD="$password" "$ORACLE_IMAGE" >/dev/null
fi

if wanted postgres; then
  # Over TCP: the image answers on its socket during its first start too.
  wait_for postgres env PGPASSWORD="$password" psql -h 127.0.0.1 -U postgres -tAc 'select 1'
  test_env+=("DXLIB_MODULE_TEST_ACTIVITY_POSTGRES=$(address postgres 5432)")
fi
if wanted mariadb; then
  wait_for mariadb mariadb -h 127.0.0.1 -uroot -p"$password" -N -e 'select 1'
  test_env+=("DXLIB_MODULE_TEST_ACTIVITY_MARIADB=$(address mariadb 3306)")
fi
if wanted sqlserver; then
  wait_for sqlserver /opt/mssql-tools18/bin/sqlcmd -C -b -S 127.0.0.1 -U sa -P "$password" -Q 'select 1'
  test_env+=("DXLIB_MODULE_TEST_ACTIVITY_SQLSERVER=$(address sqlserver 1433)")
fi
if wanted oracle; then
  wait_for oracle healthcheck.sh
  test_env+=("DXLIB_MODULE_TEST_ACTIVITY_ORACLE=$(address oracle 1521)")
fi

if [[ "${START_ONLY:-}" == 1 ]]; then
  echo "test-activity-record: START_ONLY=1, so no test runs"
  exit 0
fi

status=0
env "${test_env[@]}" go test -count=1 -p 1 "$@" ./module/audit_log/ ./module/general/ ./module/form_number_management/ || status=$?
if [[ $status -ne 0 ]]; then
  for e in "${engines[@]}"; do
    echo "== last lines of the log of ${e}" >&2
    pm logs --tail 20 "${name}-${e}" >&2 || true
  done
fi
exit "$status"
