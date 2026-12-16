# From ios/, run bundle exec ruby fastlane/test_signing.rb.
# Exercise the real lanes without signing in, contacting Apple or writing to match.
require "fastlane"
require "match"
require "sigh/options"
require "spaceship"
require "tempfile"

Fastlane.load_actions
lanes = Fastlane::FastFile.new("fastlane/Fastfile")
def lanes.is_ci = false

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

calls = []
lanes.define_singleton_method(:match) do |**options|
  # Match passes both resolved options to sigh. A .p8 accidentally supplied
  # as Fastlane's JSON key path conflicts with the in-memory API key here.
  params = FastlaneCore::Configuration.create(Match::Options.available_options, options.dup)
  FastlaneCore::Configuration.create(Sigh::Options.available_options,
                                    api_key: params[:api_key], api_key_path: params[:api_key_path])
  calls << options
end

ENV.delete("APP_STORE_CONNECT_API_KEY_PATH")
ENV.delete("APP_STORE_CONNECT_API_KEY")
ENV["APP_STORE_CONNECT_API_KEY_ID"] = "TESTKEY123"
ENV["APP_STORE_CONNECT_API_ISSUER_ID"] = "00000000-0000-0000-0000-000000000000"
Tempfile.create(["test key", ".p8"]) do |file|
  file.write(OpenSSL::PKey::EC.generate("prime256v1").private_to_pem)
  file.flush
  ENV["APP_STORE_CONNECT_P8_PATH"] = file.path
  2.times { lanes.runner.execute(:register, :ios) }
  lanes.runner.execute(:certificates, :ios, force: true)
  ENV.delete("APP_STORE_CONNECT_P8_PATH")
  ENV["APP_STORE_CONNECT_API_KEY"] = Base64.strict_encode64(File.binread(file.path))
  lanes.runner.execute(:certificates, :ios)
end
raise "Unexpected registrations" unless created == [["HagosNotify", "IOS", notify_id]]
raise "Expected Push Notifications on Hagos once" unless enabled.map(&:capability_type) == ["PUSH_NOTIFICATIONS"]
raise "Unexpected profile scope" unless calls.all? { |c| c[:type] == "appstore" && c[:app_identifier] == [app_id, notify_id] }
raise "Profile renewal must be explicit" unless calls.map { |c| c[:force] } == [true, false]
raise "Forced renewal could replace a shared certificate" unless calls.first[:renew_expired_certs] == false
