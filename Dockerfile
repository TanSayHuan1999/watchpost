FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/watchpost ./cmd/watchpost

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/watchpost /watchpost
EXPOSE 8090
ENTRYPOINT ["/watchpost"]
