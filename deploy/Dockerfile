# Build context: the workspace root (the directory holding accounts/ and
# garage/), because garage imports the unpublished accounts module.
FROM golang:1.26-alpine AS build

WORKDIR /src
COPY accounts/go.mod accounts/go.sum accounts/
COPY garage/go.mod garage/go.sum garage/
WORKDIR /src/garage
RUN GOWORK=off go mod download

WORKDIR /src
COPY accounts/ accounts/
COPY garage/ garage/
WORKDIR /src/garage
RUN CGO_ENABLED=0 GOOS=linux GOWORK=off go build -o /out/freebeamer-garage ./cmd/freebeamer-garage

FROM alpine:3.22

WORKDIR /app
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 garage
COPY --from=build /out/freebeamer-garage /app/freebeamer-garage

USER garage
EXPOSE 8080

ENTRYPOINT ["/app/freebeamer-garage"]
CMD ["serve", "--addr", ":8080"]
