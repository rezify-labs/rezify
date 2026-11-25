# Release runtime image. GoReleaser copies the prebuilt static binary in; nothing else ships.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/rezify /usr/bin/rezify
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/bin/rezify"]
CMD ["serve", "--roles", "all"]
