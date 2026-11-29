# The agent-run image (talos-config-oke7, sap ADR-0013): sap's
# agent-child image (pi + the agent child, github.com/marnyg/sap
# agent/sandbox/image.nix) with this repo's two ways of running pi by
# hand layered on top — what agent.yaml's runs use. The child mode
# stays sap's: a lease runs agent-child itself, by the digest the
# sap-provisioner's -outfit and sap-parent's -image pin.
#
#   AGENT_PROMPT set    batch: `pi -p` runs the prompt in /workspace and
#                       exits; the transcript is the Job's log.
#   AGENT_PROMPT unset  interactive: pi runs inside a detached tmux
#                       session named `agent`; the pod waits for it to
#                       end. Attach from a laptop whose kubeconfig
#                       reaches the API over the mesh:
#                         kubectl exec -it -n ai <pod> -- tmux attach
#                       (TMUX_TMPDIR=/workspace/.tmux is image env, so
#                       a bare `tmux attach` under exec finds the socket.)
#                       Detach with C-b d; the session (and the Job)
#                       lives on until pi exits or the deadline fires.
#
#   AGENT_MODEL         pi model id under the openrouter provider;
#                       default anthropic/claude-sonnet-4.6
#   OPENROUTER_API_KEY  from the sealed secret (agent.yaml); pi reads it
#
# No git: the workspace is a throwaway emptyDir. A run that ends as a
# branch + PR is a protocol #task (ADR-0037), through sap-parent.
#
# Base: `fromImage` is agent-child as this flake evaluates it (input
# `sap`, nixpkgs following ours) — its layers, not its config, so Env,
# User and WorkingDir are restated below. pi and the tools come from
# the base's /bin; this image adds only the entrypoint, tmux, the
# terminfo tmux-256color lives in, and /etc/tmux.conf. The root
# filesystem is read-only in the agent.yaml pod; /workspace (HOME, cwd)
# and /tmp are emptyDirs. The base's /etc/passwd names uid 65534 so
# tmux, git and node can resolve the user; SHELL is bash for tmux's
# default-shell.
#
# x86_64-linux only; from a laptop:
#
#   k8s/apps/sandbox/build.sh     # HUB_BUILDER=mar@nixos: build, push ghcr.io/marnyg/agent-run:<rev>
{ pkgs, lib, self, nix2container, agentChild }:
let
  entrypoint = pkgs.writeShellApplication {
    name = "agent-run-entrypoint";
    # pi itself is the base image's /bin/pi (on PATH), not a closure here.
    runtimeInputs = [ pkgs.tmux pkgs.coreutils ];
    text = ''
      export HOME=''${HOME:-/workspace}
      # tmux's socket under HOME, not /tmp: HOME is writable by
      # definition, /tmp's mode is the volume's business.
      export TMUX_TMPDIR=''${TMUX_TMPDIR:-$HOME/.tmux}
      mkdir -p "$HOME" "$TMUX_TMPDIR"
      cd "$HOME"
      model=''${AGENT_MODEL:-anthropic/claude-sonnet-4.6}

      # </dev/null: the pod's stdin is a pipe the runtime never closes,
      # and pi prepends piped stdin to the prompt — waiting for EOF
      # forever (first kata run, 2026-10-10).
      if [ -n "''${AGENT_PROMPT:-}" ]; then
        exec pi -p --no-session --provider openrouter --model "$model" -- "$AGENT_PROMPT" </dev/null
      fi

      tmux -f /etc/tmux.conf new-session -d -s agent -x 200 -y 50 -c "$HOME" \
        "pi --provider openrouter --model $(printf %q "$model")"
      echo "agent: interactive; attach with: kubectl exec -it -n ai ''${HOSTNAME:-<pod>} -- tmux attach"
      trap 'echo "agent: SIGTERM; ending the tmux session" >&2; tmux kill-session -t agent 2>/dev/null' TERM INT
      while tmux has-session -t agent 2>/dev/null; do sleep 2; done
      echo "agent: tmux session ended"
    '';
  };
  # /usr/local/bin and /etc/tmux.conf only: /etc/passwd, /workspace and
  # /tmp are the base's.
  root = pkgs.runCommand "agent-run-root" { } ''
    mkdir -p $out/usr/local/bin $out/etc
    ln -s ${entrypoint}/bin/agent-run-entrypoint $out/usr/local/bin/agent-run-entrypoint
    # docs/tmux.md in pi: extended keys so Shift/Ctrl+Enter reach pi.
    cat > $out/etc/tmux.conf <<'EOF'
    set -g extended-keys on
    set -g extended-keys-format csi-u
    set -g default-terminal "tmux-256color"
    set -g history-limit 50000
    EOF
  '';
  # tmux on /bin for `kubectl exec … -- tmux attach`; the terminfo
  # tmux-256color lives in (ncurses).
  env = pkgs.buildEnv {
    name = "agent-run-env";
    pathsToLink = [ "/bin" "/share/terminfo" ];
    paths = [ pkgs.tmux pkgs.ncurses ];
  };
in
nix2container.buildImage {
  name = "ghcr.io/marnyg/agent-run";
  tag = self.shortRev or self.dirtyShortRev or "dev";
  fromImage = agentChild;
  copyToRoot = [ root env ];
  config = {
    Entrypoint = [ "/usr/local/bin/agent-run-entrypoint" ];
    Env = [
      "PATH=/usr/local/bin:/bin"
      "SSL_CERT_FILE=/etc/ssl/certs/ca-bundle.crt"
      "HOME=/workspace"
      "TMUX_TMPDIR=/workspace/.tmux"
      "SHELL=/bin/bash"
      "TERM=xterm-256color"
      "TERMINFO_DIRS=/share/terminfo"
    ];
    User = "65534:65534";
    WorkingDir = "/workspace";
  };
}
