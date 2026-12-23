# raceTalk API image: Go control plane + the static website and portal it can serve on one node.
FROM golang:1.26 AS build
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/racetalk ./cmd/racetalk

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app/backend
COPY --from=build /out/racetalk /app/racetalk
COPY deploy/seed /app/deploy/seed
COPY website /app/website
COPY portal /app/portal
# portal/base.css is a symlink to the website stylesheet; copy the real file
COPY website/assets/site.css /app/portal/base.css
ENV RT_HTTP_ADDR=:8080 RT_SEED_DIR=/app/deploy/seed RT_WEBSITE_DIR=/app/website RT_PORTAL_DIR=/app/portal
EXPOSE 8080
USER nonroot
ENTRYPOINT ["/app/racetalk"]
CMD ["api"]
