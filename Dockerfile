FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/lecorrr/cctv-platform/internal/service.Version=${VERSION}" \
    -o /out/ ./cmd/...
RUN mkdir /empty

# One image for all services: a site without internet gets a single file. There is no shell in it.
FROM scratch
COPY --from=build /out/ /usr/local/bin/
# A new volume takes its owner from the folder that it is mounted on, so nothing has to run as root to write there.
COPY --from=build --chown=65532:65532 /empty /recordings
COPY --from=build --chown=65532:65532 /empty /videos
ENV PATH=/usr/local/bin
USER 65532:65532
CMD ["cctvctl"]
