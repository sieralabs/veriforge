FROM node:22-bookworm-slim AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
RUN npm run build && rm -f previous-assets/.gitkeep && { ls dist/assets; ls previous-assets; } | sort -u > dist/asset-manifest.txt

FROM nginxinc/nginx-unprivileged:1.27-alpine
ARG VCS_REF=unknown
LABEL org.opencontainers.image.revision=$VCS_REF
COPY --from=build /app/dist /usr/share/nginx/html
# Keep previous builds' hashed assets across generations so stale
# cached HTML still finds its bundles after a deploy. Before rebuilding,
# export the running build's assets (listed in its asset-manifest.txt,
# which unions current and retained generations) into
# previous-assets/ (gitignored, only .gitkeep is tracked), build and
# deploy, then remove the copies:
#   docker cp <dashboard>:/usr/share/nginx/html/asset-manifest.txt /tmp/
#   while read -r f; do docker cp "<dashboard>:/usr/share/nginx/html/assets/$f" apps/dashboard/previous-assets/; done < /tmp/asset-manifest.txt
# Hashed names are content-addressed, so overlap with the new build is
# identical content. The placeholder itself is never served.
COPY --from=build /app/previous-assets/ /usr/share/nginx/html/assets/
COPY nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080 8081
