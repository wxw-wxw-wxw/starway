# syntax=docker/dockerfile:1
FROM node:24.19.0-bookworm-slim AS build
WORKDIR /src
COPY starway-web/package.json starway-web/package-lock.json ./
RUN npm ci
COPY starway-web/ ./
RUN npm run build

FROM nginx:1.30.6-alpine
COPY deploy/nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /src/dist/ /usr/share/nginx/html/
