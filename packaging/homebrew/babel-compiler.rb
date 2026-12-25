class BabelCompiler < Formula
  desc "Semantic prompt compiler & self-explanatory transparent LLM proxy"
  homepage "https://github.com/XavierJu007/Babel-Compiler"
  version "2.5.0"
  license "MIT"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_macos_arm64.tar.gz"
      sha256 "REPLACE_WITH_MACOS_ARM64_SHA256_FROM_SHA256SUMS"
    else
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_macos_amd64.tar.gz"
      sha256 "REPLACE_WITH_MACOS_AMD64_SHA256_FROM_SHA256SUMS"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_linux_arm64.tar.gz"
      sha256 "REPLACE_WITH_LINUX_ARM64_SHA256_FROM_SHA256SUMS"
    else
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_linux_amd64.tar.gz"
      sha256 "REPLACE_WITH_LINUX_AMD64_SHA256_FROM_SHA256SUMS"
    end
  end

  def install
    bin.install "babel"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/babel version")
    assert_match version.to_s, shell_output("#{bin}/babel --version")
  end
end

