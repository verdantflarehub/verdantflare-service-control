# Fixed product source used only by the disposable Center browser preflight.
FROM docker.io/library/node:22-alpine AS web
WORKDIR /src
ARG HUB_SOURCE=d03276a967bfffe938fa7b663b81495980ece8c8
ARG LOGIN_SOURCE=98c1754a80295d32b5b134710d52863721a92cb3
RUN mkdir hub login \
    && wget -qO hub.tar.gz "https://codeload.github.com/verdantflarehub/verdantflare-hub/tar.gz/${HUB_SOURCE}" \
    && wget -qO login.tar.gz "https://codeload.github.com/verdantflarehub/verdantflare-login/tar.gz/${LOGIN_SOURCE}" \
    && tar -zxf hub.tar.gz -C hub --strip-components=1 \
    && tar -zxf login.tar.gz -C login --strip-components=1
RUN cd hub && npm ci && VITE_LOGIN_URL=http://localhost:18050/sign-in VITE_WWW_URL=http://localhost:18040 npm run build
RUN cd login && npm ci && VITE_HUB_URL=http://localhost:18040 VITE_USE_MOCK=false npm run build
RUN printf '%s  %s\n' b05f622d70a72daa310d05d2c071902db886d51cf1a12860221e858a4d3c7794 hub/docker/nginx.conf | sha256sum -c - \
    && sed -e 's/verdantflare-service-control\.verdantflare\.svc\.cluster\.local:8080/127.0.0.1:8080/g' \
           -e 's/verdantflare-login-api\.verdantflare\.svc\.cluster\.local:8088/127.0.0.1:8088/g' \
           -e 's/listen 8087;/listen 127.0.0.1:8087;/' hub/docker/nginx.conf > hub.conf \
    && sed -e 's/verdantflare-service-control:8080/127.0.0.1:8080/g' \
           -e 's/login-api:8088/127.0.0.1:8088/g' \
           -e 's/listen 8087;/listen 127.0.0.1:8086;/' \
           -e 's@root /usr/share/nginx/html;@root /usr/share/nginx/login;@' login/docker/nginx.local.conf > login.conf \
    && test "$(sed -nE 's/^[[:space:]]*proxy_pass http:\/\/([^/;]+).*/\1/p' hub.conf login.conf | sort -u | paste -sd, -)" = 127.0.0.1:8080,127.0.0.1:8088 \
    && ! grep -Fq '.svc.cluster.local' hub.conf login.conf \
    && printf '%s\n%s\n' "${HUB_SOURCE}" "${LOGIN_SOURCE}" > gateway-sources.txt

FROM docker.io/library/golang:1.25-alpine AS login-api
WORKDIR /src
COPY --from=web /src/login/go.mod /src/login/go.sum ./
RUN go mod download
COPY --from=web /src/login/cmd ./cmd
COPY --from=web /src/login/internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /login ./cmd/server

FROM docker.io/library/golang:1.25-alpine AS control-validation
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go test -c -o /httpapi.test ./internal/httpapi

FROM docker.io/nginxinc/nginx-unprivileged@sha256:65e3e85dbaed8ba248841d9d58a899b6197106c23cb0ff1a132b7bfe0547e4c0
STOPSIGNAL SIGTERM
COPY --from=web /src/hub/dist /usr/share/nginx/html
COPY --from=web /src/login/dist /usr/share/nginx/login
COPY --from=web /src/hub.conf /etc/nginx/conf.d/default.conf
COPY --from=web /src/login.conf /etc/nginx/conf.d/login.conf
COPY --from=web /src/gateway-sources.txt /gateway-sources.txt
COPY --from=login-api /login /login
COPY --from=control-validation /httpapi.test /httpapi.test
COPY migrations/postgres /migrations
