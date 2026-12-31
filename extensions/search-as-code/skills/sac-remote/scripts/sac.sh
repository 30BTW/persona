#!/usr/bin/env bash
# sac METHOD PATH: one call to the search-as-code extension's API at the hub. The assistant's gate decides whether
# the call may go out (listing passes; reading session history asks the user the first time per computer, project
# and scope; restoring always asks) and adds the credential.
#
# SAC_BASE is the node's gate proxy, which enforces approval and relays each accepted call to the manager.
set -euo pipefail
if [ "$#" -ne 2 ]; then
  echo "usage: sac METHOD PATH" >&2
  exit 2
fi
if [ -z "${SAC_BASE:-}" ]; then
  echo "sac: the local approval proxy is unavailable. Update Persona Link on this computer and start a new Assistant conversation." >&2
  exit 2
fi
exec curl -q --globoff -sS --fail-with-body -X "$1" -- "$SAC_BASE$2"
