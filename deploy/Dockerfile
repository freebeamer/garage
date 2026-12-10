FROM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/freebeamer-garage ./cmd/freebeamer-garage

FROM alpine:3.22

WORKDIR /app
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 garage
COPY --from=build /out/freebeamer-garage /app/freebeamer-garage

USER garage
EXPOSE 8080

ENTRYPOINT ["/app/freebeamer-garage"]
CMD ["serve", "--addr", ":8080"]
