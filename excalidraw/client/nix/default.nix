# excalidraw/client: the Excalidraw web app (bead talos-config-oupr.2),
# built from upstream's source at ONE commit with our patch series on
# top and our endpoints baked in, so the page talks to nothing but the
# origin it was loaded from. Upstream is not forked and not vendored:
# what we change is ../../patches/*.patch (README.md there), what we
# configure is ../client.env.
#
#   nix build .#excalidraw-client        — the static web root (index.html, assets/, fonts/, …)
#   nix build .#excalidraw-client-image  — the pod image (../image.nix): the web root
#                                          + ../main.go, which serves it (and whose
#                                          tests run in that build)
#
# Moving the pin — `pin` below is the only place the commit is written:
#   1. rev: the new upstream commit. hash: empty it, build, paste the
#      `got:` (or `nix flake prefetch github:excalidraw/excalidraw/<rev>`).
#   2. If upstream's package.json names another pnpm ("packageManager"),
#      `pnpm` below: its version, and the hash of the registry tarball.
#   3. deps.outputHash: empty it, build, paste the `got:`. Needed whenever
#      pnpm-lock.yaml changed — by the pin or by a patch. A stale hash
#      does not fetch the wrong thing, it fails the install with
#      ERR_PNPM_NO_OFFLINE_TARBALL.
#   4. Patches that no longer apply fail the build by name; redo them as
#      ../../patches/README.md says.
#   5. The greps of `checkPhase` below are the contract; a new hosted
#      endpoint upstream adds shows up there or in ../client.env.
#
# Why this is not fetchPnpmDeps + pnpmConfigHook: upstream requires
# pnpm >= 11 (package.json "engines"), nixpkgs here has 10, and those
# two speak pnpm 10 — they set a config key pnpm 11 refuses, and they
# normalise a store index of JSON files where pnpm 11 keeps one SQLite
# file. So pnpm is the nixpkgs derivation at upstream's version, and the
# two halves are spelled out here: `deps` (network, fixed output) and
# the offline install in `web`. When nixpkgs carries pnpm 11 and a
# fetcher for it, both go away.
#
# x86_64-linux only, like the image: the store holds the native halves
# of rollup and esbuild for that platform and no other. The output is
# the same static files wherever it was built.
{ pkgs, lib, self }:
let
  pin = {
    rev = "9743fa54f920249a594305c9306e8204b6dbeaf7"; # master, 2026-12-18
    hash = "sha256-sxLH4VfuV/tKV5mTTzrmTv1kQZBaelsD5URO0H38B7g=";
  };

  nodejs = pkgs.nodejs_24;

  # package.json: "packageManager": "pnpm@11.28.12". One tarball from the
  # npm registry; nixpkgs' recipe fits but for the files it deletes
  # (prebuilt binaries for other platforms, which moved in 11).
  pnpm = (pkgs.pnpm_10.override {
    inherit nodejs;
    version = "11.28.12";
    hash = "sha256-0MQvkjLJaFBWtDL4sHYxu6vSRdQO3pqYKRnHp62kCqc=";
  }).overrideAttrs (_: {
    preConfigure = ''
      rm -r dist/vendor dist/node_modules/@reflink/reflink-*
    '';
  });
  storeVersion = "v11"; # the directory pnpm 11 makes under --store-dir

  # Which optional (native) packages are fetched and installed. Said out
  # loud, in both halves, so the store does not depend on the builder.
  platform = "--os linux --cpu x64 --libc glibc";

  # Every ../../patches/*.patch, in lexical order (attrNames sorts). No
  # list to keep: a patch that lands in the directory is in the build.
  patchDir = ../../patches;
  patches = map (n: patchDir + "/${n}")
    (lib.filter (lib.hasSuffix ".patch") (lib.attrNames (builtins.readDir patchDir)));

  # The pin with the series applied — by `git apply`, which is how the
  # patches are made and checked (binary hunks, no fuzz).
  src = pkgs.runCommand "excalidraw-${lib.substring 0 10 pin.rev}-patched"
    {
      upstream = pkgs.fetchFromGitHub {
        owner = "excalidraw";
        repo = "excalidraw";
        inherit (pin) rev hash;
      };
      inherit patches;
      nativeBuildInputs = [ pkgs.gitMinimal ];
    } ''
    cp -r $upstream $out
    chmod -R u+w $out
    cd $out
    for p in $patches; do
      echo "applying ''${p#*-}"
      git apply "$p"
    done
  '';

  # ../client.env as an attrset: NAME=the rest of the line, verbatim. An
  # empty value stays in the environment as empty — that is how a
  # hosted default in upstream's .env.production is blanked.
  clientEnv = lib.listToAttrs (map
    (line:
      let m = builtins.match "([A-Z0-9_]+)=(.*)" line; in
      if m == null then throw "excalidraw/client/client.env: not NAME=value: ${line}"
      else lib.nameValuePair (lib.elemAt m 0) (lib.elemAt m 1))
    (lib.filter (l: l != "" && !lib.hasPrefix "#" l)
      (lib.splitString "\n" (builtins.readFile ../client.env))));

  # The packages of pnpm-lock.yaml, as pnpm 11 stores them: files/ is
  # content-addressed and repeats as it is; the index does not, and
  # goes in as text (pnpm-index.mjs says why and how). The fetch runs
  # upstream's own supply-chain check of the lockfile against the
  # registry (pnpm-workspace.yaml: minimumReleaseAge) — once, here.
  deps = pkgs.stdenvNoCC.mkDerivation {
    name = "excalidraw-client-pnpm-store";
    inherit src;
    nativeBuildInputs = [ nodejs pnpm pkgs.cacert ];
    dontConfigure = true;
    dontFixup = true;
    buildPhase = ''
      runHook preBuild
      export HOME=$TMPDIR/home
      mkdir -p $HOME
      pnpm install --frozen-lockfile --ignore-scripts ${platform} --store-dir $TMPDIR/store
      runHook postBuild
    '';
    installPhase = ''
      runHook preInstall
      mkdir -p $out
      mv $TMPDIR/store/${storeVersion}/files $out/files
      node --no-warnings ${./pnpm-index.mjs} dump $TMPDIR/store/${storeVersion}/index.db > $out/index.jsonl
      # NAR keeps one permission bit; pnpm names the files that need it.
      find $out/files -type f -name '*-exec' -exec chmod 555 {} +
      find $out/files -type f ! -name '*-exec' -exec chmod 444 {} +
      runHook postInstall
    '';
    impureEnvVars = lib.fetchers.proxyImpureEnvVars;
    outputHashMode = "recursive";
    outputHashAlgo = "sha256";
    outputHash = "sha256-DqfW0OwTnmUETT+iO/iauZG8I5bDW8wxye5uxrk6CnQ=";
  };

  web = pkgs.stdenvNoCC.mkDerivation {
    pname = "excalidraw-client";
    version = lib.substring 0 10 pin.rev;
    inherit src;
    nativeBuildInputs = [ nodejs pnpm ];

    env = clientEnv // {
      # What the app reports as its version (window.__EXCALIDRAW_SHA__).
      VITE_APP_GIT_SHA = pin.rev;
      CI = "1";
      # `pnpm run` would otherwise reinstall first, from the network.
      pnpm_config_verify_deps_before_run = "false";
    };

    # --frozen-store reads `deps` where it lies; only the index is made
    # anew. --trust-lockfile because the check it skips asks the
    # registry, and ran in `deps`. --ignore-scripts: the four packages
    # upstream allows an install script (pnpm-workspace.yaml allowBuilds)
    # do not need it to build the app — the output is byte for byte that
    # of upstream's own `pnpm install && pnpm build:app:docker`.
    configurePhase = ''
      runHook preConfigure
      export HOME=$TMPDIR/home
      store=$TMPDIR/store/${storeVersion}
      mkdir -p $HOME $store
      ln -s ${deps}/files $store/files
      node --no-warnings ${./pnpm-index.mjs} load $store/index.db < ${deps}/index.jsonl
      pnpm install --offline --frozen-lockfile --frozen-store --trust-lockfile \
        --ignore-scripts --package-import-method clone-or-copy ${platform} \
        --store-dir $TMPDIR/store
      patchShebangs node_modules/{*,.*}
      runHook postConfigure
    '';

    buildPhase = ''
      runHook preBuild
      pnpm build:app:docker
      runHook postBuild
    '';

    installPhase = ''
      runHook preInstall
      cp -r excalidraw-app/build $out

      # The UI font. Upstream's build rewrites its four @font-face rules to
      # "the CDN, else ./Assistant-*.woff2" (scripts/woff2/woff2-vite-plugins.js)
      # and emits no such files: off the CDN — which our CSP refuses — the
      # UI would fall back to a system font. Put the fallback where the
      # stylesheet in assets/ looks for it.
      cp packages/excalidraw/fonts/Assistant/Assistant-*.woff2 $out/assets/

      # The two things in a build that do not repeat. sitemap.xml is
      # https://excalidraw.com at the minute of the build, and wrong here
      # anyway; sw.js.map names the random directory workbox bundled the
      # service worker in.
      rm $out/sitemap.xml
      sed -i -E 's|"sources":\["[./]*/[0-9a-f]{32}/sw\.js"\]|"sources":["sw.js"]|' $out/sw.js.map
      runHook postInstall
    '';

    # The bead's contract, on every build: nothing of Excalidraw's hosted
    # backends anywhere in the output, and nothing that loads from another
    # origin in the document. (The CDN and Google Fonts URLs that remain
    # in assets/ are listed in ../../patches/README.md; the CSP of
    # ../main.go is what keeps them from being fetched.)
    doInstallCheck = true;
    installCheckPhase = ''
      runHook preInstallCheck
      hosted='oss-collab\.excalidraw\.com|json\.excalidraw\.com/api|oss-ai\.excalidraw\.com|excalidraw-room-persistence'
      if grep -raEl "$hosted" $out; then
        echo "excalidraw-client: a hosted backend is in the files above" >&2; exit 1
      fi
      if grep -aEo "simpleanalyticscdn|digitaloceanspaces|fonts\.googleapis|fonts\.gstatic|app\.excalidraw\.com|$hosted" $out/index.html; then
        echo "excalidraw-client: index.html still names the hosts above" >&2; exit 1
      fi
      grep -q ${pin.rev} $out/assets/index-*.js
      runHook postInstallCheck
    '';

    passthru = { inherit src deps pnpm pin; };
    meta = {
      description = "Excalidraw's web app at a pinned upstream commit, same-origin only";
      homepage = "https://github.com/excalidraw/excalidraw";
      license = lib.licenses.mit;
      platforms = [ "x86_64-linux" ];
    };
  };

  # What serves it (../main.go): pure Go, standard library only — no
  # go.sum, so `vendorHash = null`, as vmpower. Its tests run in the build.
  mkServer = { pkgs' }: pkgs'.buildGo126Module {
    pname = "excalidraw-client-server";
    version = "0.1.0";
    src = lib.fileset.toSource {
      root = ../.;
      fileset = lib.fileset.unions [
        ../go.mod
        (lib.fileset.fileFilter (f: f.hasExt "go") ../.)
      ];
    };
    vendorHash = null;
    env.CGO_ENABLED = 0;
    ldflags = [ "-s" "-w" ];
    # The module is …/excalidraw/client, and `client` says nothing in a
    # process list.
    postInstall = ''
      mv $out/bin/client $out/bin/excalidraw-client
    '';
    meta.description = "serves the Excalidraw web root, same-origin CSP and cache headers";
    meta.mainProgram = "excalidraw-client";
  };
in
{
  inherit web;
  server = mkServer { pkgs' = pkgs; };
  serverStatic = mkServer { pkgs' = pkgs.pkgsStatic; };
}
