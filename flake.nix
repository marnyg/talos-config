# Dev shell + repo checks:
#
#   nix develop --impure         the devenv shell (talosctl, quint, nickel, …)
#   nix fmt                      treefmt: nixpkgs-fmt + yamlfmt (repo defaults)
#   nix flake check --impure     canonical full check — formatting + every
#                                package/devShell derivation evaluates and builds
#
# `--impure` is required, not optional: the devenv flake-parts module
# reads $PWD (builtins.getEnv) to find the project root, and a pure
# evaluation fails with "devenv was not able to determine the current
# directory" while checking devShells.default. devenv's own guide
# (devenv.sh/guides/using-with-flakes) documents --impure as the way to
# use it from a flake; the alternatives (a `devenv-root` file input
# overridden per invocation, or dropping devShells from the outputs so
# `nix flake check` skips them) trade a flag for a hack, so the flag it
# is. Everything except the devShell evaluates pure.
{
  description = "Homelab Kubernetes cluster configuration";

  inputs = {
    treefmt-nix.url = "github:numtide/treefmt-nix";

    flake-parts.url = "github:hercules-ci/flake-parts";
    nixpkgs.url = "github:nixos/nixpkgs/nixos-unstable";

    # The sovereign-actor protocol, extracted 2026-11-28 (ADR-0052): the
    # hub requires its Go modules by tag (config-server/go.mod) and takes
    # the native pieces from here — libiroh_ffi to link iroh-go against,
    # the iroh-relay it runs as a child. Same nixpkgs, so the Rust builds
    # are the same store paths as before the extraction.
    sap.url = "github:marnyg/sap";
    sap.inputs.nixpkgs.follows = "nixpkgs";

    devenv.url = "github:cachix/devenv";
    nix2container.url = "github:nlewo/nix2container";
    nix2container.inputs = { nixpkgs.follows = "nixpkgs"; };
  };

  outputs = { nixpkgs, flake-parts, ... }@inputs:
    flake-parts.lib.mkFlake { inherit inputs; } {
      imports = [
        inputs.devenv.flakeModule
        inputs.treefmt-nix.flakeModule
      ];
      systems = nixpkgs.lib.systems.flakeExposed;

      perSystem = { pkgs, self', inputs', lib, ... }:
        let
          sshKey = "$HOME/.ssh/id_ed25519";
          sap = inputs'.sap.packages;
          # The hub binary (cgo against sap's iroh-go, -tags iroh) and its
          # static variant for the fly image. See config-server/nix/default.nix.
          configServer = import ./config-server/nix { inherit pkgs lib sap; self = self'; };
          # The workout tracker (epic yz75): pure Go, no cgo. See
          # workouts/nix/default.nix.
          workouts = import ./workouts/nix { inherit pkgs lib; self = self'; };
          # The task app (epic 3vp0): pure Go, no cgo. See tasks/nix/default.nix.
          tasks = import ./tasks/nix { inherit pkgs lib; self = self'; };
          # The VM power switch (f0jl): pure Go, stdlib only, no go.sum.
          # See vmpower/nix/default.nix.
          vmpower = import ./vmpower/nix { inherit pkgs lib; self = self'; };
          # The health-data archive (spike ujfj, tasks 5kpj, psv6): pure
          # Go, one dependency (the FIT decoder its read side uses), so a
          # go.sum and a vendorHash. See health/nix/default.nix.
          health = import ./health/nix { inherit pkgs lib; self = self'; };
          # The bank record (spike z7jp): pure Go, stdlib only, no go.sum.
          # See finance/nix/default.nix.
          finance = import ./finance/nix { inherit pkgs lib; self = self'; };
          # The homeostat (epic geon): pure Go (modernc sqlite), no cgo.
          # See homeostat/nix/default.nix.
          homeostat = import ./homeostat/nix { inherit pkgs lib; self = self'; };
          # Excalidraw's web app (epic oupr): upstream at one pinned commit
          # with excalidraw/patches on top, built with pnpm, and the stdlib
          # Go server its image runs. See excalidraw/client/nix/default.nix.
          excalidrawClient = import ./excalidraw/client/nix { inherit pkgs lib; self = self'; };
          # The Excalidraw blob store (epic oupr): pure Go, stdlib only.
          # See excalidraw/store/nix/default.nix.
          excalidrawStore = import ./excalidraw/store/nix { inherit pkgs lib; self = self'; };
        in
        lib.mkMerge [
          {
            treefmt.config = {
              programs.nixpkgs-fmt.enable = true;
              programs.yamlfmt.enable = true;
            };
            packages.talosctl = pkgs.talosctl;

            # The hub. cgo (iroh) since talos-config-e8d; recipe, vendorHash
            # caveats and the static/musl variant live in config-server/nix.
            #   nix build .#config-server-bin      host build + test suite
            #   nix build .#config-server-static   musl, what the fly image ships (linux)
            #   nix build .#hub-image              the fly image (linux; fly/image.nix)
            packages.config-server-bin = configServer.bin;
            # nix build .#workouts-bin   — bin/workouts + the module's go test
            packages.workouts-bin = workouts.bin;
            # nix build .#tasks-bin      — bin/tasks + the module's go test
            packages.tasks-bin = tasks.bin;
            # nix build .#vmpower-bin    — bin/vmpower + the module's go test
            packages.vmpower-bin = vmpower.bin;
            # nix build .#health-bin     — bin/health + the module's go test
            packages.health-bin = health.bin;
            # nix build .#finance-bin    — bin/finance + the module's go test
            packages.finance-bin = finance.bin;
            # nix build .#homeostat-bin  — bin/homeostat + the module's go test
            packages.homeostat-bin = homeostat.bin;
            # nix build .#actual-push    — the ledger → Actual pusher + its
            # tests (finance/actual-push/default.nix).
            packages.actual-push = import ./finance/actual-push { inherit pkgs lib; };
            # nix build .#excalidraw-client — the static web root: pinned
            # upstream + excalidraw/patches, same-origin endpoints baked in
            # (excalidraw/client/nix/default.nix; x86_64-linux).
            packages.excalidraw-client = excalidrawClient.web;
            # nix build .#excalidraw-store-bin — bin/excalidraw-store + the module's go test
            packages.excalidraw-store-bin = excalidrawStore.bin;

            # sap's native pieces, re-exported for hand-run go builds and
            # scripts/test-iroh.sh:
            #   CGO_LDFLAGS="-L$(nix build .#iroh-ffi-static --print-out-paths)/lib"
            packages.iroh-ffi-static = sap.iroh-ffi-static;
            packages.iroh-relay = sap.iroh-relay;

            packages.config-server = pkgs.writeShellApplication {
              name = "config-server";
              runtimeInputs = [ pkgs.git ];
              text = ''
                exec ${self'.packages.config-server-bin}/bin/config-server \
                  --root "$(git rev-parse --show-toplevel)/talos" "$@"
              '';
            };

            # nix run .#encrypt-secrets — encrypt secrets patches and talosconfig files
            apps.encrypt-secrets = {
              type = "app";
              meta.description = "Encrypt talos/talosconfig and every clusters/**/*secrets.yaml to .age (ssh key + wallet-derived age recipient)";
              program = toString (pkgs.writeShellScript "encrypt-secrets" ''
                set -euo pipefail
                cd "$(git rev-parse --show-toplevel)/talos"
                # Cluster secrets are additionally encrypted to the
                # wallet-derived age recipient (public, committed — derive
                # with `recover -age-recipient -sig <unseal-sig>`) so the
                # config server can decrypt them at unseal time. The ssh
                # key stays as a second recipient for break-glass.
                FLY_RECIP=""
                if [ -f age-recipient.txt ]; then
                  FLY_RECIP="-r $(cat age-recipient.txt)"
                elif [ -f fly-recipient.txt ]; then
                  echo "WARNING: using legacy fly-recipient.txt — migrate to age-recipient.txt" >&2
                  FLY_RECIP="-r $(cat fly-recipient.txt)"
                fi
                # Encrypt talosconfig (SSH key only — fly never needs admin creds)
                if [ -f talosconfig ]; then
                  ${pkgs.age}/bin/age -R "${sshKey}.pub" -o talosconfig.age talosconfig
                  echo "Encrypted talosconfig"
                fi
                # Encrypt cluster secrets
                # Match by suffix, not by exact name: an exact-name list
                # silently skips any new secret file (worker-secrets.yaml
                # was the first), which fails open — plaintext left
                # unencrypted and only .gitignore standing between it and
                # a commit.
                find clusters -type f -name '*secrets.yaml' | while IFS= read -r f; do
                  # shellcheck disable=SC2086
                  ${pkgs.age}/bin/age -R "${sshKey}.pub" $FLY_RECIP -o "$f.age" "$f"
                  echo "Encrypted $f"
                done
              '');
            };

            # nix run .#decrypt-secrets — decrypt all .age files
            apps.decrypt-secrets = {
              type = "app";
              meta.description = "Decrypt talos/talosconfig.age and every clusters/**/*.age with the ssh key";
              program = toString (pkgs.writeShellScript "decrypt-secrets" ''
                set -euo pipefail
                cd "$(git rev-parse --show-toplevel)/talos"
                for f in talosconfig.age $(find clusters -type f -name '*.age'); do
                  [ -f "$f" ] || continue
                  out="''${f%.age}"
                  ${pkgs.age}/bin/age -d -i "${sshKey}" -o "$out" "$f"
                  echo "Decrypted $out"
                done
              '');
            };

            # nix run .#edit-secrets -- <file> — decrypt, edit, re-encrypt
            apps.edit-secrets = {
              type = "app";
              meta.description = "Decrypt one secrets file, open it in $EDITOR, re-encrypt if changed";
              program = toString (pkgs.writeShellScript "edit-secrets" ''
                set -euo pipefail
                EDITOR="''${EDITOR:-nano}"
                FILE="''${1:?Usage: nix run .#edit-secrets -- <file>}"
                ENC="$FILE.age"

                if [ -f "$ENC" ]; then
                  ${pkgs.age}/bin/age -d -i "${sshKey}" -o "$FILE" "$ENC"
                fi

                BEFORE=$(sha256sum "$FILE")
                $EDITOR "$FILE"
                AFTER=$(sha256sum "$FILE")

                if [ "$BEFORE" != "$AFTER" ] || [ ! -f "$ENC" ]; then
                  ${pkgs.age}/bin/age -R "${sshKey}.pub" -o "$ENC" "$FILE"
                  echo "Re-encrypted $ENC."
                else
                  echo "No changes."
                fi
              '');
            };

            # nix run .#kubeconfig — fetch the admin kubeconfig over the
            # mesh and point it at the control plane's mesh name.
            # `talosctl kubeconfig` writes cluster.controlPlane.endpoint
            # (cp1's declared LAN address since P2.5) as the server; that
            # is the kubelets' endpoint, not the admin's, and it is
            # unreachable from a remote desktop on the irohup tun. The
            # apiServer certSANs already carry the mesh name
            # (talos/clusters/homelab/cluster.yaml).
            apps.kubeconfig = {
              type = "app";
              meta.description = "Write $KUBECONFIG via talosctl, server rewritten to https://<cp>.mesh.internal:6443 (irohup tun)";
              program = toString (pkgs.writeShellScript "kubeconfig" ''
                set -euo pipefail
                root="$(git rev-parse --show-toplevel)"
                cd "$root/talos"
                YQ="${pkgs.yq-go}/bin/yq"
                KUBECONFIG="''${KUBECONFIG:-$root/kubeconfig}"
                TALOSCONFIG="''${TALOSCONFIG:-$root/talos/talosconfig}"
                export KUBECONFIG TALOSCONFIG

                # The control plane's declared name — the one machine
                # whose meta.yaml points at the controlplane base.
                cp=""
                for m in machines/*/meta.yaml; do
                  if [ "$($YQ '.config' "$m")" = "base/controlplane.yaml" ]; then
                    cp=$($YQ '.name' "$m")
                    break
                  fi
                done
                [ -n "$cp" ] || { echo "no machines/*/meta.yaml with config: base/controlplane.yaml" >&2; exit 1; }

                cluster=$($YQ '.cluster.clusterName' clusters/*/cluster.yaml | head -1)

                ${pkgs.talosctl}/bin/talosctl kubeconfig "$KUBECONFIG" --force
                ${pkgs.kubectl}/bin/kubectl config set-cluster "$cluster" \
                  --server "https://$cp.mesh.internal:6443" >/dev/null
                echo "Wrote $KUBECONFIG (server https://$cp.mesh.internal:6443)"
              '');
            };

            # nix run .#apply [-- <mac>] — fetch the hub-composed config
            # over the identity plane and apply it. Never composes locally:
            # the hub injects overlay identity, certSANs, and disk
            # encryption at serve time, so a locally composed config would
            # strip that state from a running machine. Everything is by
            # name on the irohup tun (359.8.2.4 / 359.9.1): the hub at
            # http://hub.mesh.internal (hub-http facet, admins only) and
            # the control plane at <cp>.mesh.internal, whose apid proxies
            # to every member by hostname (hostDNS.resolveMemberNames) —
            # the talosconfig shape, and it does not need each node on
            # the identity plane — which is why it survived w1 running
            # the agentless factory image until qb5q (2026-09-19).
            # Needs the talos-mesh daemon up and this device
            # enrolled as an admin. Override the hub with APPLY_HUB.
            apps.apply = {
              type = "app";
              meta.description = "talosctl apply-config the hub-composed config to every machine (or one MAC) over the identity plane (irohup tun)";
              program = toString (pkgs.writeShellScript "apply" ''
                set -euo pipefail
                cd "$(git rev-parse --show-toplevel)/talos"

                YQ="${pkgs.yq-go}/bin/yq"
                HUB="''${APPLY_HUB:-http://hub.mesh.internal}"
                FILTER="''${1:-}"

                # The endpoint: the one machine whose meta.yaml points at
                # the controlplane base.
                cp=""
                for m in machines/*/meta.yaml; do
                  if [ "$($YQ '.config' "$m")" = "base/controlplane.yaml" ]; then
                    cp=$($YQ '.name' "$m")
                    break
                  fi
                done
                [ -n "$cp" ] || { echo "no machines/*/meta.yaml with config: base/controlplane.yaml" >&2; exit 1; }

                apply_machine() {
                  local mac_dir="$1"
                  local mac name host composed

                  mac=$(basename "$mac_dir")
                  name=$($YQ '.name // ""' "$mac_dir/meta.yaml")
                  # The node identifier apid on the endpoint dials for -n:
                  # on a control plane every -n is dialed as <target>:50000
                  # with SNI <target> (never short-circuited to itself), so
                  # it must be a name the machine resolves for itself and
                  # carries in its apid cert SANs — its hostname. That is
                  # the declared name unless meta.yaml says otherwise
                  # (cp1's generated hostname until t7b2).
                  host=$($YQ '.hostname // .name // ""' "$mac_dir/meta.yaml")

                  if [ -z "$name" ] || [ "$name" = "null" ]; then
                    echo "Skipping $mac — no name in meta.yaml" >&2
                    return 0
                  fi

                  echo "Applying to $mac (node $host via $cp.mesh.internal) — hub-composed config from $HUB"

                  if ! composed=$(${pkgs.curl}/bin/curl -fsS --connect-timeout 10 "$HUB/config?mac=$mac"); then
                    echo "ERROR: could not fetch hub-composed config for $mac from $HUB." >&2
                    echo "Local composing is not a fallback: it would strip serve-time state (overlay identity, certSANs, disk encryption)." >&2
                    echo "Check: is the talos-mesh daemon up and enrolled as an admin (dscacheutil -q host -a name hub.mesh.internal)? Is the hub unsealed (/status)?" >&2
                    exit 1
                  fi

                  # Dry-run first. Two things a re-serve must never do by
                  # surprise: touch systemDiskEncryption on an installed
                  # machine (the LUKS header was keyed at install; Talos
                  # re-keys slot 1 only at boot, after slot 0 (KMS) opens
                  # the volume — so the node boots only if the hub is
                  # unsealed and reachable during that boot; cause so far:
                  # a directory rename, see meta.yaml installMAC), and
                  # reboot the node. APPLY_REKEY=1 says the passphrase
                  # change is deliberate (ADR-0028's exit: drop installMAC,
                  # re-key by reboot — check the hub is unsealed first,
                  # `kmsprobe`); APPLY_REBOOT=1 says you meant the reboot.
                  dry=$(${pkgs.talosctl}/bin/talosctl \
                    -e "$cp.mesh.internal" -n "$host" \
                    --talosconfig talosconfig \
                    apply-config --dry-run --file <(echo "$composed") 2>&1) || { echo "$dry" >&2; return 1; }
                  if echo "$dry" | grep -qE '^[-+] .*(passphrase|systemDiskEncryption|provider: luks2)' && [ "''${APPLY_REKEY:-}" != 1 ]; then
                    echo "$dry" >&2
                    echo "REFUSED: the diff for $mac touches systemDiskEncryption. The composed passphrase is not the one on disk — if this machine was installed under another directory MAC, set installMAC in its meta.yaml (recover -recovery to verify). If the re-key IS intended (dropping installMAC, ADR-0028), make sure the hub is unsealed and rerun with APPLY_REKEY=1 APPLY_REBOOT=1: Talos re-keys slot 1 at the next boot after slot 0 (KMS) opens the volume." >&2
                    return 1
                  fi
                  if echo "$dry" | grep -q 'with a reboot' && [ "''${APPLY_REBOOT:-}" != 1 ]; then
                    echo "$dry" >&2
                    echo "REFUSED: applying to $mac needs a reboot. Rerun with APPLY_REBOOT=1 if that is intended." >&2
                    return 1
                  fi

                  ${pkgs.talosctl}/bin/talosctl \
                    -e "$cp.mesh.internal" -n "$host" \
                    --talosconfig talosconfig \
                    apply-config --file <(echo "$composed")
                }

                if [ -n "$FILTER" ]; then
                  mac_normalized=$(echo "$FILTER" | tr ':' '-')
                  apply_machine "machines/$mac_normalized"
                else
                  # One unreachable machine (declared but not installed,
                  # powered off) must not stop the rest: report and go on,
                  # fail at the end.
                  failed=""
                  for d in machines/*/; do
                    [ -f "$d/meta.yaml" ] || continue
                    if ! (apply_machine "''${d%/}"); then
                      echo "FAILED: $(basename "$d")" >&2
                      failed="$failed $(basename "$d")"
                    fi
                  done
                  if [ -n "$failed" ]; then
                    echo "apply failed for:$failed" >&2
                    exit 1
                  fi
                fi
              '');
            };

            devenv.shells.default = {
              name = "talos-config";
              imports = [ ];
              packages = with pkgs; [
                self'.packages.talosctl
                self'.packages.config-server
                kubectl
                k9s
                age
                jq
                kubeseal
                flyctl
                # dig: verifying split DNS on the tun (dig @198.18.0.2
                # cp1.mesh.internal) is a routine check.
                dnsutils
                # quint: design-level model checking of the seal/enrollment/
                # approval lifecycles (verification/quint/, epic
                # talos-config-7wg). Bundles Apalache + JVM for `quint verify`.
                quint
                # nickel: contract-checks the real durable artifacts against
                # their snapshot invariants (verification/nickel/, currently
                # talos/mesh-policy-v3.yaml) — the per-value complement to the
                # quint models' all-traces verification.
                nickel
              ];
              enterShell = ''
                cd_talos="$(git rev-parse --show-toplevel)/talos"
                for f in "$cd_talos"/talosconfig.age $(find "$cd_talos/clusters" -name '*.age' 2>/dev/null); do
                  [ -f "$f" ] || continue
                  out="''${f%.age}"
                  if [ ! -f "$out" ] || [ "$f" -nt "$out" ]; then
                    age -d -i "${sshKey}" -o "$out" "$f"
                    echo "Decrypted $out"
                  fi
                done

                export TALOSCONFIG="$cd_talos/talosconfig"
                export KUBECONFIG=$(git rev-parse --show-toplevel)/kubeconfig
              '';
            };
          }
          # Linux-only (pkgsStatic on darwin still links libSystem): a plain mkIf on
          # the attribute would leave a defined-but-valueless option behind
          # that `nix flake check` trips over; mkMerge drops it cleanly.
          (lib.mkIf pkgs.stdenv.isLinux {
            packages.config-server-static = configServer.static;
            # nix build .#hub-image; nix run .#hub-image.copyToRegistry —
            # the fly image (fly/image.nix; driver: fly/deploy.sh).
            packages.hub-image = import ./fly/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              configServer = configServer.static;
              irohRelay = configServer.irohRelayStatic;
            };
            # nix build .#gateway-image — the in-cluster gateway pod's image
            # (k8s/apps/gateway/image.nix; driver: k8s/apps/gateway/build.sh).
            packages.gateway-image = import ./k8s/apps/gateway/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              configServer = configServer.static;
            };
            packages.workouts-static = workouts.static;
            # nix build .#workouts-image — the tracker's pod image
            # (workouts/image.nix; driver: workouts/build.sh).
            packages.workouts-image = import ./workouts/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              workouts = workouts.static;
            };
            packages.tasks-static = tasks.static;
            # nix build .#tasks-image — the task app's pod image
            # (tasks/image.nix; driver: tasks/build.sh).
            packages.tasks-image = import ./tasks/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              tasks = tasks.static;
            };
            packages.vmpower-static = vmpower.static;
            # nix build .#vmpower-image — the power switch's pod image
            # (vmpower/image.nix; driver: vmpower/build.sh).
            packages.vmpower-image = import ./vmpower/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              vmpower = vmpower.static;
            };
            packages.health-static = health.static;
            # nix build .#health-image — the archive's and the courier's
            # pod image (health/image.nix; driver: health/build.sh).
            packages.health-image = import ./health/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              health = health.static;
            };
            packages.finance-static = finance.static;
            # nix build .#finance-image — the capturer's and the read
            # side's pod image (finance/image.nix; driver: finance/build.sh).
            packages.finance-image = import ./finance/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              finance = finance.static;
            };
            packages.homeostat-static = homeostat.static;
            # nix build .#homeostat-image — the homeostat's pod image
            # (homeostat/image.nix; driver: homeostat/build.sh).
            packages.homeostat-image = import ./homeostat/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              homeostat = homeostat.static;
            };
            # nix build .#actual-push-image — its pod image
            # (finance/actual-push/image.nix; driver: build.sh there).
            packages.actual-push-image = import ./finance/actual-push/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              actualPush = import ./finance/actual-push { inherit pkgs lib; };
            };
            # nix build .#excalidraw-client-image — the web root and the
            # server in front of it, as a pod image
            # (excalidraw/client/image.nix; driver: build.sh there).
            packages.excalidraw-client-image = import ./excalidraw/client/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              web = excalidrawClient.web;
              server = excalidrawClient.serverStatic;
            };
            packages.excalidraw-store-static = excalidrawStore.static;
            # nix build .#excalidraw-store-image — the blob store's pod image
            # (excalidraw/store/image.nix; driver: excalidraw/store/build.sh).
            packages.excalidraw-store-image = import ./excalidraw/store/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              excalidrawStore = excalidrawStore.static;
            };
            # The actors, network, agent-child and agent-parent images are
            # sap's (github.com/marnyg/sap: actors/build.sh,
            # actors/net/deploy.sh, agent/sandbox/build.sh, agent/build.sh);
            # k8s/apps pins them by digest.
            # nix build .#agent-run-image — agent.yaml's batch/tmux runs:
            # sap's agent-child with this repo's modes on top
            # (k8s/apps/sandbox/image.nix; driver: its build.sh).
            packages.agent-run-image = import ./k8s/apps/sandbox/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
              agentChild = sap.agent-child-image;
            };
            # nix build .#forgejo-runner-image — the in-cluster CI runner
            # (k8s/apps/forgejo-runner/image.nix; driver: its build.sh).
            packages.forgejo-runner-image = import ./k8s/apps/forgejo-runner/image.nix {
              inherit pkgs lib;
              self = inputs.self;
              nix2container = inputs'.nix2container.packages.nix2container;
            };
          })
        ];
    };
}
