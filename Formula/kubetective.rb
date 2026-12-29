# KubeTective Homebrew formula.
#
# Install with the one-liner:
#   brew install gledilami/kubetective/kubetective
# Homebrew auto-taps github.com/GlediLami/homebrew-kubetective, which carries
# a copy of this file. Keep both in sync at release time (CONTRIBUTING.md).
#
# The url/sha256 point at the tagged release tarball (kept in sync by
# hack/update-formula.sh — see CONTRIBUTING.md).

class Kubetective < Formula
  desc "Kubernetes incident investigation engine with explainable, calibrated scoring"
  homepage "https://github.com/GlediLami/kubetective"
  url "https://github.com/GlediLami/kubetective/archive/refs/tags/v1.2.0.tar.gz"
  sha256 "d8f38b9d7ccc1e87baad1460a831056d7823299eeb70d1c47e3a21927f7f5c7a"
  license "Apache-2.0"

  depends_on "go" => :build

  def install
    system "go", "build", "-trimpath", "-ldflags", "-s -w", "-o", "kubetective", "./cmd/kubetective"
    system "go", "build", "-trimpath", "-ldflags", "-s -w", "-o", "kubectl-investigate", "./cmd/kubectl-investigate"
    bin.install "kubetective"
    bin.install "kubectl-investigate"
  end

  test do
    assert_match "kubetective", shell_output("#{bin}/kubetective --help")
    assert_match "investigate", shell_output("#{bin}/kubectl-investigate --help")
  end
end
