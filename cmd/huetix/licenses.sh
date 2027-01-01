#!/bin/sh
# Collect notices only for the four Linux executables shipped in this image.
set -eu
out=/licenses
mkdir -p "$out/go"
cp "$(go env GOROOT)/LICENSE" "$out/go/LICENSE"
go env GOVERSION > "$out/go/version"
go list -deps -mod=readonly -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' \
    ./cmd/huetix ./cmd/huetix-password ./cmd/huetix-rollout ./cmd/huetix-update-check > /tmp/huetix-deps
LC_ALL=C sort -u /tmp/huetix-deps > /tmp/huetix-modules
while read -r module version dir; do
    [ -n "$module" ] || continue
    dest="$out/go/$module"
    mkdir -p "$dest"
    found=false
    for file in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE* "$dir"/COPYRIGHT* "$dir"/PATENTS*; do
        [ -f "$file" ] || continue
        cp "$file" "$dest/"
        found=true
    done
    if [ "$found" != true ]; then
        echo "Missing license for $module $version" >&2
        exit 1
    fi
    printf '%s %s\n' "$module" "$version"
done < /tmp/huetix-modules > "$out/go/modules.txt"
test -s "$out/go/modules.txt"
