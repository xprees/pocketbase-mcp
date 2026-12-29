# Your binary in place of the image's. Keep the version here and in go.mod equal.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /pocketbase .

FROM ghcr.io/xprees/pocketbase-mcp:0.43.3-1
COPY --from=build /pocketbase /pb/pocketbase
COPY mcp.yaml /pb/mcp.yaml
COPY pb_migrations /pb/pb_migrations
COPY pb_hooks /pb/pb_hooks
