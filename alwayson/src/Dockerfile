# Optional image for running alwayson in-cluster (falls back to in-cluster
# config when no kubeconfig is present).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /alwayson ./cmd/alwayson

FROM gcr.io/distroless/static:nonroot
COPY --from=build /alwayson /alwayson
USER nonroot:nonroot
ENTRYPOINT ["/alwayson"]
CMD ["--log-format=json"]
