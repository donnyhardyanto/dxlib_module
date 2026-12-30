#!/usr/bin/env bash
# Runs the tests that need a real MariaDB (the form number counter of module/form_number_management, and the fragments
# and the handlers of a user's state of module/user_management) against a throwaway MariaDB container.
#
#   tools/test-mariadb.sh [go test flags...]      e.g. tools/test-mariadb.sh -race -v
#
# PODMAN overrides the container command (default: podman). The container is removed afterwards.
# Podman takes a free port of the host for each run, so that two runs can go at once; MARIADB_TEST_PORT sets a fixed one.
set -euo pipefail

PODMAN=${PODMAN:-podman}
IMAGE=docker.io/library/mariadb:11.4.5
NAME=dxlib-module-mariadb-test-$$
PORT=${MARIADB_TEST_PORT:-}
ROOT_PASSWORD=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')

cd "$(dirname "$0")/.."

$PODMAN run -d --rm --name "$NAME" -p "127.0.0.1:$PORT:3306" -e MARIADB_ROOT_PASSWORD="$ROOT_PASSWORD" \
  -e MARIADB_DATABASE=form_number_management "$IMAGE" >/dev/null
trap '$PODMAN stop -t 2 "$NAME" >/dev/null 2>&1 || true' EXIT INT TERM

ADDRESS=$($PODMAN port "$NAME" 3306/tcp) || true
if [ -z "$ADDRESS" ]; then
  echo "test-mariadb: '$PODMAN port $NAME 3306/tcp' gave no address for MariaDB container $NAME" >&2
  $PODMAN logs "$NAME" >&2 || true
  exit 1
fi

# The image answers on its socket during its first-start set-up too, so wait for a query over TCP.
i=0
until $PODMAN exec "$NAME" mariadb -h 127.0.0.1 -uroot -p"$ROOT_PASSWORD" -N -e 'select 1' 2>/dev/null | grep -q 1; do
  i=$((i + 1))
  if [ "$i" -gt 300 ]; then
    echo "test-mariadb: MariaDB container $NAME did not answer a query within 60 s" >&2
    $PODMAN logs "$NAME" >&2 || true
    exit 1
  fi
  sleep 0.2
done

DXLIB_MODULE_TEST_MARIADB=$ADDRESS DXLIB_MODULE_TEST_MARIADB_ROOT_PASSWORD=$ROOT_PASSWORD \
  go test -count=1 "$@" ./module/form_number_management/ ./module/user_management/
