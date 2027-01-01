# Public Huetix guide

Build the public reference from the same localized articles that the owner gateway serves from `backend/gateway/ownerweb/guide/guide.js`. The export renders one HTML page per article and language. English starts at `/`, Russian at `/ru/`, and Simplified Chinese at `/zh/`. Bookmarks such as `/#ru/networks/step-4` resolve to `/ru/networks/#step-4`. An obsolete article or section opens the closest matching page in the requested language.

## Local build

From the repository root, export the guide to an empty staging directory with Docker Buildx.

```sh
guide_site_dir=$(mktemp -d)
docker buildx build --target public-guide --output "type=local,dest=$guide_site_dir" .
```

For local editing, use Node.js 24 or later.

```sh
npm --prefix tools/huetix-guide-site ci --no-audit --no-fund
guide_site_dir=$(mktemp -d)
npm --prefix tools/huetix-guide-site run build -- "$guide_site_dir"
```

Serve the output with directory indexes enabled and preserve the directory structure. The browser loads the search index on demand as a local JavaScript module under the existing same-origin scripts rule. The HTML, CSS, JavaScript, icons and fonts all come from the output directory. The published documentation points readers to the product site, repository and guest demo.

Deploy the generated directory as a single snapshot and retain the previous version for rollback. The static site is separate from the application image.
