FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/exposure .

FROM alpine:3.20
RUN mkdir -p /data && chmod 777 /data
COPY --from=build /out/exposure /usr/local/bin/exposure
ENV PORT=8080 DATA_DIR=/data
EXPOSE 8080
CMD ["/usr/local/bin/exposure"]
