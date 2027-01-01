class Spndr < Formula
  desc "Spend caps and workflows for AI models, on your own computer"
  homepage "https://github.com/ghostbytestudios/spndr"
  version "2.0.0"
  license all_of: ["GPL-3.0-or-later", "MIT"]

  def install
    odie "Draft formula only. Add the url and sha256 of each archive from the release, then install."
    bin.install "spndr", "spndr-engine"
  end

  service do
    run [opt_bin/"spndr", "start", "--foreground"]
    keep_alive successful_exit: false
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/spndr --version")
    assert_match version.to_s, shell_output("#{bin}/spndr-engine version")
  end
end
