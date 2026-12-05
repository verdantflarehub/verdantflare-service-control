FROM docker.io/library/golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/control ./cmd/control
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/skill-market-validation ./cmd/skill-market-validation
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/skill-version-state ./cmd/skill-version-state
# Compile only. Integration tests execute in the isolated Center workload, not CI.
RUN CGO_ENABLED=0 GOOS=linux go test -c -o /out/store.test ./internal/store
RUN CGO_ENABLED=0 GOOS=linux go test -c -o /out/httpapi.test ./internal/httpapi

FROM gcr.io/distroless/static-debian12:nonroot
# Match the production Control image; validation must not use a looser profile.
ENV GOMEMLIMIT=128MiB
COPY --from=build /out/control /control
COPY --from=build /out/skill-market-validation /skill-market-validation
COPY --from=build /out/skill-version-state /skill-version-state
COPY --from=build /out/store.test /store.test
COPY --from=build /out/httpapi.test /httpapi.test
COPY migrations/postgres /migrations
USER 65532:65532
ENTRYPOINT ["/skill-market-validation"]
