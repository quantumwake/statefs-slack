# home.sh: gateway.sh and run.sh read this file first. It gives the run an
# empty home folder, so no program of the run can read or write what the person
# who runs it keeps there: ~/.statefs, ~/.statefs-ai, ~/.parley, ~/.kube.
# Docker keeps its own settings (where its engine is). No statefs
# identity comes from the environment either.
unset KUBECONFIG STATEFS_DIRECTORY STATEFS_TENANT STATEFS_KEY_FILE STATEFS_PRIVATE_KEY \
  STATEFS_API_KEY STATEFS_ID_TOKEN STATEFS_ID_TOKEN_COMMAND
export DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}"
E2E_HOME=$(mktemp -d "${TMPDIR:-/tmp}/statefs-slack-e2e.XXXXXX")
export HOME="$E2E_HOME"
unset XDG_CONFIG_HOME XDG_DATA_HOME XDG_CACHE_HOME XDG_STATE_HOME
home_down() { rm -rf -- "${E2E_HOME:?}"; }
trap home_down EXIT  # the scripts set a trap of their own later, which calls it too
