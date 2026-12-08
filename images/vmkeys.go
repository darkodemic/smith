package images

import _ "embed"

// UbuntuCloudImageSigningKey is the public key that signs the SHA256SUMS of
// Ubuntu's cloud images ("UEC Image Automatic Signing Key
// <cdimage@ubuntu.com>", fingerprint D2EB 4462 6FDD C30B 513D 5BB7 1A5D 6C4C
// 7DB8 7C81), exported from keyserver.ubuntu.com on 2026-11-05. The VM
// image build (ADR-0037 D2) accepts a base image only when the list that
// names its checksum carries a valid signature by this key, and the lock
// pins the fingerprint the embedded key must have.
//
//go:embed vm/keys/ubuntu-cloud-image-signing-key.asc
var UbuntuCloudImageSigningKey []byte

// DockerAptKey is the signing key of Docker's apt repository ("Docker
// Release (CE deb) <docker@docker.com>", fingerprint 9DC8 5822 9FC7 DD38
// 854A E2D8 8D81 803C 0EBF CD88), downloaded from
// https://download.docker.com/linux/ubuntu/gpg on 2026-11-05. The VM image
// build hands it to the guest as the signed-by key of the docker-ce
// repository, after checking its fingerprint against the lock.
//
//go:embed vm/keys/docker-apt.asc
var DockerAptKey []byte
