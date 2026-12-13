#!/usr/bin/env bash
# Adds a release's .deb packages to the apt repository (a checkout of Spanwire/apt, served by GitHub Pages)
# and signs it again: pool/ keeps the newest APT_KEEP versions (default 3, ADR 0018), dists/stable/main lists them
# per architecture. Older versions stay downloadable from their GitHub release.
#   publish-apt.sh <folder with the .deb files> <checkout of Spanwire/apt>
# The signing key must already be in gpg's keyring; APT_SIGNING_FINGERPRINT picks it when there are several.
set -euo pipefail
debs=$(cd "$1" && pwd)
repo=$(cd "$2" && pwd)
dist=stable
component=main
archs=(amd64 arm64)
keep=${APT_KEEP:-3}
[[ $keep =~ ^[1-9][0-9]*$ ]] || { echo "APT_KEEP must be a positive number, not '$keep'" >&2; exit 1; }

shopt -s nullglob
packages=("$debs"/*.deb)
[ ${#packages[@]} -gt 0 ] || { echo "no .deb files in $debs" >&2; exit 1; }

pool=$repo/pool/$component/s/spanwire-station
mkdir -p "$pool"
cp "${packages[@]}" "$pool/"

# Prune: every version but the newest $keep leaves pool/ for all architectures, before the index is made from it.
versions=()
for deb in "$pool"/spanwire-station_*.deb; do
  name=${deb##*/spanwire-station_}
  versions+=("${name%_*.deb}")
done
mapfile -t old < <(printf '%s\n' "${versions[@]}" | sort -uV | head -n -"$keep")
for version in "${old[@]}"; do
  echo "pruning spanwire-station $version"
  rm -f "$pool/spanwire-station_${version}_"*.deb
done

cd "$repo"
for arch in "${archs[@]}"; do
  dir=dists/$dist/$component/binary-$arch
  mkdir -p "$dir"
  apt-ftparchive --arch "$arch" packages pool >"$dir/Packages"
  gzip -9nkf "$dir/Packages"
done

apt-ftparchive \
  -o "APT::FTPArchive::Release::Origin=Spanwire" \
  -o "APT::FTPArchive::Release::Label=Spanwire" \
  -o "APT::FTPArchive::Release::Suite=$dist" \
  -o "APT::FTPArchive::Release::Codename=$dist" \
  -o "APT::FTPArchive::Release::Components=$component" \
  -o "APT::FTPArchive::Release::Architectures=${archs[*]}" \
  -o "APT::FTPArchive::Release::Description=Spanwire station" \
  release "dists/$dist" >"dists/$dist/Release.new"
mv "dists/$dist/Release.new" "dists/$dist/Release"

key=()
[ -n "${APT_SIGNING_FINGERPRINT:-}" ] && key=(--local-user "$APT_SIGNING_FINGERPRINT")
rm -f "dists/$dist/InRelease" "dists/$dist/Release.gpg"
gpg --batch --yes "${key[@]}" --clearsign -o "dists/$dist/InRelease" "dists/$dist/Release"
gpg --batch --yes "${key[@]}" --armor --detach-sign -o "dists/$dist/Release.gpg" "dists/$dist/Release"
echo "published ${#packages[@]} packages to $repo (dists/$dist), keeping ${keep} versions"
