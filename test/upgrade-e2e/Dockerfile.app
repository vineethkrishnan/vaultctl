FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION
LABEL org.opencontainers.image.version=$VERSION
COPY bin/vaultctl-$VERSION /usr/local/bin/vaultctl
USER nonroot:nonroot
HEALTHCHECK --interval=2s --timeout=2s --start-period=2s --retries=3 \
  CMD ["/usr/local/bin/vaultctl", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/vaultctl"]
CMD ["server"]
