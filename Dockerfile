# The countermark image. GoReleaser builds it from the release binaries:
# goreleaser release --snapshot --clean
#
# distroless/static has CA certificates and time zones and nothing else, not
# even a shell. The nonroot tag runs as user 65532.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/countermark /usr/bin/countermark
USER nonroot:nonroot
WORKDIR /work
ENV DO_NOT_TRACK=1
ENTRYPOINT ["/usr/bin/countermark"]
