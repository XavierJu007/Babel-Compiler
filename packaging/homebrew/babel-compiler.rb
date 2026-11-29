class BabelCompiler < Formula
  desc "Semantic prompt compiler & self-explanatory transparent LLM proxy"
  homepage "https://github.com/XavierJu007/Babel-Compiler"
  version "1.1.0"
  license "MIT"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_macos_arm64.tar.gz"
      sha256 "5f4e43529d28b3ac4d43e3fd1716991fa3bd0fcc32851b85c4793c19450e9adc"
    else
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_macos_amd64.tar.gz"
      sha256 "0ec70dfcb21097f93de18005eda7d0652925631236df8e085ae6a92c1a47af4f"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_linux_arm64.tar.gz"
      sha256 "d88409ee2a58368ec3a18d7db999031aa0d86284b75ed07da1e5d20e86906d3a"
    else
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_linux_amd64.tar.gz"
      sha256 "717ab2f720772d2ba13f8809904db1a666edf10a51f870d20a70876355e24b1b"
    end
  end

  def install
    bin.install "babel"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/babel -version")
  end
end
