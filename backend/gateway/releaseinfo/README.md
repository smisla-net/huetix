# Self-host release availability, v1

`Check` compares the verified Huetix installation profile with a
signed stable Linux/amd64 candidate. It returns an allowlisted status and
versions, plus a **separate** prospective high-water checkpoint. It never
fetches metadata, contacts a registry, installs anything, writes a file, or
notifies a recipient. An opt-in [independent observer](../../../docs/operator/updates.md) handles synchronization. The owner route only reads local files.

## Trust and wire

- Local, independently verified commissioning supplies the exact OCI
  repository, pinned Ed25519 public key, installed stable `major.minor.patch`,
  actual source SHA/manifest/config digests, actual PG schema, and the
  previous accepted floor (or an independently packaged initial checkpoint).
  Pin the repository and key independently of the update server. The owner
  maintains the clock, manages key rotation, and protects the accepted
  checkpoint against rollback. A missing checkpoint prevents verification.
- The separate authenticated publisher serializes the complete `Metadata`
  struct using Go `encoding/json.Marshal` in its declared order. No BOM,
  trailing newline, whitespace, duplicate/unknown fields, omitted mandatory fields,
  prerelease/build suffixes, or tags. Detached signature: raw 64-byte
  Ed25519 over `huetix/selfhost/release-metadata/v1` then one NUL byte then
  exactly the canonical JSON. Format is `huetix.selfhost.release.v1`,
  channel `stable`, platform `linux/amd64`. Unix UTC seconds; no future
  issue time, exclusive expiration and maximum 14-day validity. The writer
  and key management are outside this package. An optional final `history` array holds 1–6 objects with ordered `version` and `summary` fields (plain printable text, no angle brackets, at most 400 UTF-8 bytes). Use strictly descending stable versions starting with the release. Existing notices without history keep their exact bytes. Older checkers reject this extension, so use the matching observer and reader before enabling it.
- Reusing a sequence is valid only with the exact same SHA-256 metadata
  body, release and issue time. Lower sequence, backward issue time, lower
  numeric version, or a same-version changed release is refused. Renewal
  at a higher sequence may extend time without changing release facts. A
  fully verified incompatible newest release still requests monotone
  checkpoint advancement: falling back to an earlier version must not turn
  incompatibility into an update offer.
- Candidate OCI manifest/config **bytes** must match both signed SHA-256
  digests; the manifest must reference the exact config and length. This
  narrow proof requires a Linux/amd64 stock `gateway` OCI image config,
  exact build SHA label, the stock nonroot UID/GID, runtime default and
  exact entrypoint/command. It accepts a platform image manifest, not an
  index, tag header, artifact appendix or staging image. The signed manifest
  commits to the layer descriptors. This is not a layer download/content
  check, a registry availability test, or an attestation of a currently
  running container or its runtime overrides. The trusted resolver and real
  package publisher remain release gates. The format follows the
  [OCI manifest](https://github.com/opencontainers/image-spec/blob/v1.1.1/manifest.md)
  and [OCI config](https://github.com/opencontainers/image-spec/blob/v1.1.1/config.md)
  geometry, narrowed to the current stock image.

## Linux operator command

The [update guide](../../../docs/operator/updates.md) supplies an independent
local consumer, built with `go build ./cmd/huetix-update-check`. Its
`record` command verifies the separately pinned profile under the same
nonblocking exclusive lease as the shared reader. It writes a strictly newer
accepted checkpoint in the trusted directory, syncs, renames, syncs the
directory and checks the committed bytes before reporting a candidate.
An exact retry syncs the directory again. Incompatible releases also advance
the verified floor. Keep the clock and profile trustworthy and protect the
whole trusted directory against rollback. This is local crash consistency.
A restored old directory is outside this protection. Systemd scheduling is
optional. No publisher, installer, installed identity or owner API is
commissioned by this command.

The local JSON files are the canonical Go structs in
[localread](localread/read_linux.go), with at most one terminal LF.
The profile uses format `huetix.release-check.profile.v1`, repository,
public_key_hex, installed_version, installed_image and installed_schema,
in that order. The checkpoint uses format `huetix.release-check.checkpoint.v1`,
scope_sha256, subject_sha256, sequence, published_at and release. Never create
an initial trusted checkpoint from a staged candidate.

## Consumer requirements

Read-only transport must independently anchor the configured publisher and
cap payloads before invoking the verifier. An authenticated owner-only
caller must serialize checks under one scope lock and commit an exact
nonzero returned checkpoint without rollback **before** using a verified
result. Never propose an update from an expired cached result, publish from a
failed persistence step, or treat unavailable as current. Failure output
never contains an unverified candidate version, paths, raw provider data,
URLs, JSON, or keys. A future Telegram sender can use only these safe facts
and the existing authorized operator route; notification itself is
separate and never authorizes an update.

A displayed candidate does not authorize preflight, backup, maintenance,
migration or rollback. Those require their own reviewed package, exact
plan/hash and explicit owner confirmation. Check the installed profile and the deployment procedure independently.

## Static HTTPS distribution

The package name is a lower-case DNS registry with one or more simple
repository path segments, up to 128 characters. The publisher remains
independently pinned. Use the separate Linux tool `huetix-release-pack`
and the [operator procedure](../../../docs/operator/updates.md).
A canonical JSON object containing `metadata`, `signature`, `manifest`,
`config` in order, each standard base64 of exact bytes, is served as
`stable.json`. No image layers are included. A successful sync advances
the high-water mark before publishing the verified snapshot in the inbox.
The reader checks the signed bytes and the exact current floor again.
The local synchronization time is operational data and never a trust root.
