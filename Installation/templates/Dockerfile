FROM debian:13-slim

# Install all packages needed for QEMU, KVM and the virtual TPM chip
RUN apt-get update && apt-get install -y \
    qemu-system-x86 \
    qemu-utils \
    ovmf \
    swtpm \
    swtpm-tools \
    novnc \
    python3 \
    iproute2 \
    iptables \
    zstd \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/*

# Symlink for a stable default noVNC web root
RUN ln -sf /usr/share/novnc/vnc.html /usr/share/novnc/index.html

# Create working directories inside the container
RUN mkdir -p /data /win_data /lin_data /mac_data /var/run/swtpm

# Expose the internal noVNC console port
EXPOSE 8006
