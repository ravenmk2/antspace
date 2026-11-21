# The release build embeds web/dist in antspace before creating the runtime image.
FROM alpine:3.24.2

RUN apk add --no-cache ca-certificates \
    && addgroup -g 10001 antspace \
    && adduser -D -u 10001 -G antspace antspace \
    && mkdir -p /app/conf /app/data \
    && chmod 0755 /app/conf \
    && chmod 700 /app/data \
    && chown antspace:antspace /app/data

WORKDIR /app
COPY --chmod=0555 antspace /app/antspace

USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/app/antspace"]
CMD ["serve"]
