FROM golang:1.22-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/solos3 ./cmd/solos3

FROM debian:bookworm-slim
COPY --from=build /out/solos3 /usr/local/bin/solos3
EXPOSE 9000
ENTRYPOINT ["solos3"]
