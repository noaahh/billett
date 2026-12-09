{
  lib,
  buildGoModule,
  version,
}:

buildGoModule (finalAttrs: {
  pname = "billett";
  inherit version;

  # Only what the Go build reads, so edits to docs, CI or deploy files keep
  # the source hash and the build cached.
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../cmd
      ../internal
    ];
  };

  vendorHash = "sha256-K0VWaeXdb++sIjoo3O2P7tTydG0vCkzGDCQI1Ay/k3E=";

  # modernc.org/sqlite is pure Go; matching the Dockerfile keeps the binary
  # static and the two builds comparable.
  env.CGO_ENABLED = 0;

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${finalAttrs.version}"
  ];

  doInstallCheck = true;
  installCheckPhase = ''
    runHook preInstallCheck
    [ "$($out/bin/billett version)" = "${finalAttrs.version}" ]
    runHook postInstallCheck
  '';

  meta = {
    description = "Turns SBB receipt emails into a personal journey log";
    homepage = "https://github.com/noaahh/billett";
    license = lib.licenses.mit;
    mainProgram = "billett";
    platforms = lib.platforms.unix;
  };
})
