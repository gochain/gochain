# Build GoChain in a stock Go builder container
FROM golang:1.27-trixie AS builder

RUN apt-get update && apt-get install -y build-essential git gcc
ENV D=/gochain
ENV GOFLAGS="-buildvcs=false"
WORKDIR $D
# cache dependencies
ADD go.mod $D
ADD go.sum $D
RUN go mod download
# build
ADD . $D
RUN cd $D && make all && mkdir -p /tmp/gochain && cp $D/bin/* /tmp/gochain/

# Pull all binaries into a second stage deploy alpine container
FROM debian:trixie

# RUN apk add --no-cache ca-certificates
RUN apt-get update && apt-get install -y ca-certificates git && rm -rf /var/lib/apt/lists/*
COPY --from=builder /tmp/gochain/* /usr/local/bin/
EXPOSE 6060 8545 8546 30303 30303/udp 30304/udp
CMD [ "gochain" ]
