FROM alpine:3.24

RUN apk add --no-cache \
    go \
    g++ \
    sdl2-dev \
    libdrm-dev \
    linux-headers \
    bash \
    curl \
    zstd \
    cpio \
    findutils \
    xorriso \
    dosfstools \
    mtools \
    grub \
    grub-efi \
    squashfs-tools

WORKDIR /workspace
ENTRYPOINT ["/bin/bash", "/workspace/build/build-iso.sh"]
