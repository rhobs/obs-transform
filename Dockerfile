FROM docker.io/library/golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY pkg/ pkg/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /obs-transform ./cmd/obs-transform

FROM scratch
COPY LICENSE /LICENSE
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /obs-transform /obs-transform
USER 65532:65532
EXPOSE 9000 8080
ENTRYPOINT ["/obs-transform"]
