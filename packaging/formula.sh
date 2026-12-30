#!/usr/bin/env bash
# Prints the Homebrew formula for a release. It installs the archives of the
# release, so that nobody has to compile gRPC.
#
# usage: formula.sh VERSION CHECKSUMS
#
# VERSION is a tag such as v1.2.3, and CHECKSUMS the file checksums.txt of the
# release.
set -euo pipefail

if [[ $# -ne 2 ]]; then
  echo "usage: $0 VERSION CHECKSUMS" >&2
  exit 2
fi
tag="$1"
checksums="$2"

archive() { # system
  local sum
  sum="$(awk -v file="trawl-$1.tar.gz" '$2 == file {print $1}' "$checksums")"
  if [[ ! "$sum" =~ ^[0-9a-f]{64}$ ]]; then
    echo "error: $checksums has no checksum for $1" >&2
    exit 1
  fi
  echo "      url \"https://github.com/Aditya-Tripuraneni/trawl/releases/download/$tag/trawl-$1.tar.gz\""
  echo "      sha256 \"$sum\""
}
# Assigned first, because a failure inside of a here-document would go unnoticed.
macos_arm64="$(archive macos-arm64)"
macos_x86_64="$(archive macos-x86_64)"
linux_arm64="$(archive linux-arm64)"
linux_x86_64="$(archive linux-x86_64)"

cat <<EOF
class Trawl < Formula
  desc "Search whole codebases with regular expressions through an index"
  homepage "https://github.com/Aditya-Tripuraneni/trawl"
  version "${tag#v}"
  license "Apache-2.0"

  on_macos do
    depends_on macos: :sequoia

    on_arm do
$macos_arm64
    end
    on_intel do
$macos_x86_64
    end
  end

  on_linux do
    on_arm do
$linux_arm64
    end
    on_intel do
$linux_x86_64
    end
  end

  def install
    programs = %w[trawl trawl-index trawl-ingest trawl-server trawl-shard]
    libexec.install programs
    bin.install_symlink programs.map { |program| libexec/program }
    pkgshare.install "licenses"
    doc.install Dir["docs/*"]
  end

  def caveats
    <<~EOS
      To let your coding agents search with trawl:
        trawl -setup
      Before uninstalling, stop its servers and delete its indexes:
        trawl -clear
    EOS
  end

  test do
    ENV["TRAWL_CACHE"] = testpath/"cache"
    (testpath/"project/main.go").write "package main\n\nfunc main() {}\n"
    cd "project" do
      system "git", "init", "--quiet"
      system "git", "add", "main.go"
      system "git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--quiet", "--message=test"
      assert_equal "main.go:3:func main() {}\n", shell_output("#{bin}/trawl 'func +main'")
    end
  ensure
    system bin/"trawl", "-clear"
  end
end
EOF
