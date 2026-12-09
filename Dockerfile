FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /sf ./cmd/the-social-factory && mkdir /data

# distroless/static has CA certs and tzdata (account time zones) and runs as nonroot.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /sf /sf
COPY --from=build --chown=nonroot:nonroot /data /data
ENV DATA_DIR=/data ADDR=:8080
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/sf"]
CMD ["serve"]
