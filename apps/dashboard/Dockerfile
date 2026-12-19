FROM node:22-bookworm-slim AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
RUN npm run build && rm -f previous-assets/.gitkeep

FROM nginxinc/nginx-unprivileged:1.27-alpine
ARG VCS_REF=unknown
LABEL org.opencontainers.image.revision=$VCS_REF
COPY --from=build /app/dist /usr/share/nginx/html
# Keep the previous build's hashed assets for one generation so stale
# cached HTML still finds its bundles after a deploy. Before rebuilding,
# copy the running dashboard's assets into previous-assets/ (gitignored,
# only .gitkeep is tracked), build and deploy, then remove the copies:
#   docker cp <dashboard>:/usr/share/nginx/html/assets/. apps/dashboard/previous-assets/
# Hashed names are content-addressed, so overlap with the new build is
# identical content. The placeholder itself is never served.
COPY --from=build /app/previous-assets/ /usr/share/nginx/html/assets/
COPY nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080 8081
