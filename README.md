# Metal Stack Hammer

Hammer is used to boot a bare metal server via PXE together with the Metal Stack kernel. Hammer is a initrd which runs a small golang binary as init process. This does the following actions:

- Ensures all interfaces are up
- Check if the server was booted in UEFI, if not modify the bios to uefi and reboots
- Wipes as existing disks by either:
  - run secure erase if possible by using the mechanism in modern disks, this is true for most SSD´s and NVME disks.
  - If not possible run mkfs.ext4 --discard on the disks.
- Gather HW information and report them back to metal-api:
  - CPU Core count
  - Memory count
  - Disks with their size and device path
  - Network adapters which have an active uplink with their interface name, own mac address and mac address of the switch chassis where this network card is connected to. 2 distinct switch chassis are required.
  - IPMI interface with mac and ipaddress.
  - create a metal user on IPMI with a strong password
- Set BIOS boot order to contain only PXE and Hard Disk as possible options.
- Wait until a `machine create` command was issued from metal-api

## OS Images

The image url of an allocation can either point to a lz4 compressed tarball served via http(s), with a `.md5` file next to it, or to an OCI artifact in a registry:

- `https://images.metal-stack.io/metal-os/ubuntu/24.04/img.tar.lz4`
- `oci://ghcr.io/metal-stack/os/ubuntu:24.04` or `oci://ghcr.io/metal-stack/os/ubuntu@sha256:...`

An OCI artifact must contain exactly one layer with media type `application/vnd.metal-stack.os-image.tar.lz4`, which is the same lz4 compressed tarball. If the reference points to an image index, the manifest for `linux` and the architecture of metal-hammer is selected. The layer is streamed from the registry and unpacked without being stored locally, its sha256 digest is verified at the end. Only anonymous pulls are supported, registries on `localhost` or loopback addresses are accessed via plain http.

Such an artifact can be pushed with [oras](https://oras.land):

```bash
oras push ghcr.io/metal-stack/os/ubuntu:24.04 img.tar.lz4:application/vnd.metal-stack.os-image.tar.lz4
```

### OCI Mirror

If the kernel commandline contains `OCI_MIRROR`, which can be configured in the boot configuration of the partition, OCI artifacts are pulled from this mirror first, e.g. the partition local [metal-image-cache-sync](https://github.com/metal-stack/metal-image-cache-sync):

```
OCI_MIRROR=http://images.metal-stack.io
```

The value is a registry host with an optional port, if prefixed with `http://` the mirror is accessed via plain http, otherwise https is used. The origin registry is added as first path segment of the repository on the mirror, e.g. `oci://ghcr.io/metal-stack/os/ubuntu:24.04` is pulled as `images.metal-stack.io/ghcr.io/metal-stack/os/ubuntu:24.04`. If the artifact cannot be pulled from the mirror before streaming the os image layer started, e.g. because the mirror is not reachable or does not contain the artifact, it is pulled from the origin registry. Origin registries with a port cannot be mirrored.

## Local Testing

```bash
make clean initrd vagrant-up
```

## Create a PXE boot initrd with u-root

In order to be able to create an initrd image which is suitable to boot a bare metal server with the required tools to discover and install the target os, we use u-root.

### Quickstart

- download u-root:

```bash
go get -u github.com/u-root/u-root
```

- build the initrd

```bash
make initrd
```

### check content

```bash
cpio -itv < metal-hammer-initrd.img
```

### start it

```bash
make vagrant-up
```
