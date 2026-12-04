ARG GOLANG_BASE=docker.io/library/golang:1.25-alpine

FROM ${GOLANG_BASE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/control ./cmd/control
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/survey-storage ./cmd/survey-storage
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/skill-ops-role ./cmd/skill-ops-role
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/skill-version-state ./cmd/skill-version-state

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/asset-ops-role ./cmd/asset-ops-role

FROM docker.io/library/debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg && rm -rf /var/lib/apt/lists/*
# 1 GiB workload candidate; runtime soft target leaves parser/RSS room.
ENV GOMEMLIMIT=640MiB
COPY --from=build /out/control /control
COPY --from=build /out/survey-storage /survey-storage
COPY --from=build /out/skill-ops-role /skill-ops-role
COPY --from=build /out/skill-version-state /skill-version-state
COPY --from=build /out/asset-ops-role /asset-ops-role
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/control"]
