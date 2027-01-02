FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags=-s -o /out/migpack-controller ./cmd/migpack-controller

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/migpack-controller /migpack-controller
ENTRYPOINT ["/migpack-controller"]
