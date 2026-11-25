# Release runtime image. GoReleaser copies the prebuilt static binary in; nothing else ships.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/rezify /usr/bin/rezify
USER 65532:65532
# Listen on every interface; Rezify then refuses to start until you choose TLS
# (REZIFY_TLS_MODE) or declare a TLS proxy (REZIFY_TLS_BEHIND_PROXY=true together
# with REZIFY_TRUSTED_PROXIES).
ENV REZIFY_HTTP_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["/usr/bin/rezify"]
CMD ["serve", "--roles", "all"]
