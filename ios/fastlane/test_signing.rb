# From ios/, run bundle exec ruby fastlane/test_signing.rb.
# Exercise the real lanes without signing in, contacting Apple or writing to match.
require "fastlane"
require "spaceship"

Fastlane.load_actions
lanes = Fastlane::FastFile.new("fastlane/Fastfile")
def lanes.is_ci = false
def lanes.require_api_key = :test_key

# Start with the existing Hagos app and no extension or push capability.
ids = Spaceship::ConnectAPI::BundleId
app_id = "dev.hagos.ios"
notify_id = "#{app_id}.notify"
app = ids.new("app", { "identifier" => app_id })
apps = { app_id => app }
created = []
enabled = []
ids.define_singleton_method(:find) { |id| apps[id] }
ids.define_singleton_method(:create) do |name:, platform:, identifier:|
  created << [name, platform, identifier]
  apps[identifier] = Object.new
end
app.define_singleton_method(:get_capabilities) { enabled }
app.define_singleton_method(:create_capability) do |type|
  enabled << Spaceship::ConnectAPI::BundleIdCapability.new("push", { "capabilityType" => type })
end

2.times { lanes.runner.execute(:register, :ios) }
raise "Unexpected registrations" unless created == [["HagosNotify", "IOS", notify_id]]
raise "Expected Push Notifications on Hagos once" unless enabled.map(&:capability_type) == ["PUSH_NOTIFICATIONS"]

calls = []
lanes.define_singleton_method(:match) { |**options| calls << options }
lanes.runner.execute(:certificates, :ios)
lanes.runner.execute(:certificates, :ios, force: true)
raise "Unexpected profile scope" unless calls.all? { |c| c[:type] == "appstore" && c[:app_identifier] == [app_id, notify_id] }
raise "Profile renewal must be explicit" unless calls.map { |c| c[:force] } == [false, true]
raise "Forced renewal could replace a shared certificate" unless calls.last[:renew_expired_certs] == false
