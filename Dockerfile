FROM golang:1.22-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/locals3 ./cmd/locals3

FROM debian:bookworm-slim
COPY --from=build /out/locals3 /usr/local/bin/locals3
EXPOSE 9000
ENTRYPOINT ["locals3"]
