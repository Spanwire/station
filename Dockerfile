# The hub's image (ghcr.io/spanwire/station). The station is a Go binary of its own and is not in it.
# Build: full deps, next build (standalone output). Debian like the runtime image, so the build sees the same libc.
FROM node:26-trixie-slim AS build
WORKDIR /app
COPY hub/package.json hub/package-lock.json ./
# No install scripts: better-sqlite3 has a binding.gyp, so npm would compile it, and the image has no compiler. Its prebuilt binaries
# (x64 and arm64) are in the package and are what it loads.
RUN npm ci --ignore-scripts
COPY hub/ ./
ENV NEXT_TELEMETRY_DISABLED=1
RUN npm run build && mkdir /data

# Runtime: only the standalone server and its traced deps. Distroless: Node and the libraries it links against, the system's CA
# certificates, and no shell or package manager.
FROM gcr.io/distroless/nodejs26-debian13
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 DATA_DIR=/data PORT=3100 HOSTNAME=0.0.0.0
COPY --from=build /app/.next/standalone ./
COPY --from=build /app/.next/static ./.next/static
COPY --from=build /data /data
COPY hub/docker-entrypoint.mjs ./
VOLUME /data
EXPOSE 3100
# GET /health: the app opened with its settings and its database answers. A 503 is unhealthy.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/nodejs/bin/node", "-e", "fetch(`http://127.0.0.1:${process.env.PORT}/health`).then((r) => process.exit(r.ok ? 0 : 1), () => process.exit(1))"]
# --use-system-ca: HTTPS (the sign-in provider, SMTP) is checked against the system's trust store (conventions: HTTPS clients).
# Starts as root only to switch to the owner of /data (docker-entrypoint.mjs).
ENTRYPOINT ["/nodejs/bin/node", "--use-system-ca", "docker-entrypoint.mjs"]
