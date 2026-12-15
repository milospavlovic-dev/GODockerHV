package vm

import "fmt"

// CloudImagesSubdir holds each host's downloaded cloud images, inside its
// DisksRoot.
const CloudImagesSubdir = ".cloud-images"

// CloudImage is an official cloud image a VM can be made from. URL and
// SumsURL are fixed here, never taken from a request.
type CloudImage struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	SumsURL string `json:"sums_url"`
	Algo    string `json:"algo"` // sha512 | sha256, the hash SumsURL lists
	File    string `json:"file"`
	MinGB   int    `json:"min_gb"` // the image's own disk size, rounded up
}

var cloudImages = []CloudImage{
	{
		Key:     "debian-13",
		Name:    "Debian 13 (trixie)",
		URL:     "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2",
		SumsURL: "https://cloud.debian.org/images/cloud/trixie/latest/SHA512SUMS",
		Algo:    "sha512",
		File:    "debian-13-genericcloud-amd64.qcow2",
		MinGB:   4,
	},
	{
		Key:     "ubuntu-24.04",
		Name:    "Ubuntu 24.04 LTS",
		URL:     "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img",
		SumsURL: "https://cloud-images.ubuntu.com/noble/current/SHA256SUMS",
		Algo:    "sha256",
		File:    "noble-server-cloudimg-amd64.img",
		MinGB:   4,
	},
}

func CloudImages() []CloudImage {
	return append([]CloudImage(nil), cloudImages...)
}

func LookupCloudImage(key string) (CloudImage, error) {
	for _, img := range cloudImages {
		if img.Key == key {
			return img, nil
		}
	}
	return CloudImage{}, fmt.Errorf("unknown cloud image %q", key)
}
