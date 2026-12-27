cask "repose-desktop" do
  arch arm: "arm64", intel: "x64"

  version "0.1.0"
  sha256 arm:   "REPLACE_WITH_ARM64_DMG_SHA256",
         intel: "REPLACE_WITH_X64_DMG_SHA256"

  url "https://github.com/Heracraft/repose-desktop/releases/download/desktop-v#{version}/Repose-#{version}-macos-#{arch}.dmg",
      verified: "github.com/Heracraft/repose-desktop/"
  name "Repose"
  desc "Persistent Linux microVMs for coding agents"
  homepage "https://repose.run"

  depends_on macos: ">= :ventura"

  app "Repose.app"

  zap trash: [
    "~/Library/Application Support/repose-desktop",
    "~/Library/Caches/run.repose.desktop",
    "~/Library/Preferences/run.repose.desktop.plist",
    "~/Library/Saved Application State/run.repose.desktop.savedState",
  ]
end
