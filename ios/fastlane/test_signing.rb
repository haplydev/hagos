# From ios/, run bundle exec ruby fastlane/test_signing.rb.
# Exercise the real lanes without signing in, contacting Apple or writing to match.
require "fastlane"
require "match"
require "deliver"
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
share_id = "#{app_id}.share"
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
raise "Unexpected registrations" unless created == [["HagosNotify", "IOS", notify_id], ["HagosShare", "IOS", share_id]]
raise "Expected Push Notifications on Hagos once" unless enabled.map(&:capability_type) == ["PUSH_NOTIFICATIONS"]
raise "Unexpected profile scope" unless calls.all? { |c| c[:type] == "appstore" && c[:app_identifier] == [app_id, notify_id, share_id] }
raise "Profile renewal must be explicit" unless calls.map { |c| c[:force] } == [true, false]
raise "Forced renewal could replace a shared certificate" unless calls.first[:renew_expired_certs] == false

# The App Store page lanes: the version from the project, the build only
# when submitting, never released by themselves, and no screenshots step
# while there are none.
uploads = []
lanes.define_singleton_method(:upload_to_app_store) do |**options|
  # Unknown or wrongly typed options fail here as they would in deliver.
  # Actions run from ios/, and some options check that their file is there.
  Dir.chdir("..") do
    FastlaneCore::Configuration.create(Deliver::Options.available_options, options.reject { |k, _| k == :api_key })
  end
  uploads << options
end
ENV["APP_STORE_CONNECT_P8_PATH"] = "/unused.p8"
lanes.define_singleton_method(:app_store_connect_api_key) { |**_| { key_id: "TESTKEY123" } }
Dir.chdir("fastlane") do
  project = File.read("../Hagos.xcodeproj/project.pbxproj")
  version = project[/MARKETING_VERSION = (.+);/, 1]
  build = project[/CURRENT_PROJECT_VERSION = (.+);/, 1]
  lanes.runner.execute(:metadata, :ios)
  lanes.runner.execute(:review, :ios)
  lanes.runner.execute(:metadata, :ios, { version: "9.8.7" })
  meta, review, early = uploads
  raise "Expected three uploads, got #{uploads.size}" unless uploads.size == 3
  raise "metadata did not take the version it got" unless early[:app_version] == "9.8.7" && early[:submit_for_review] == false

  begin
    lanes.runner.execute(:metadata, :ios, { version: "next" })
  rescue FastlaneCore::Interface::FastlaneError => e
    raise unless e.message.include?("not like 1.2.3")
  else
    raise "metadata took a version that is not one"
  end

  raise "Unexpected version #{meta[:app_version]}" unless meta[:app_version] == version && review[:app_version] == version
  raise "metadata must not pick or submit a build" unless meta[:build_number].nil? && meta[:submit_for_review] == false
  raise "review must submit build #{build}" unless review[:build_number] == build && review[:submit_for_review] == true
  raise "A release must wait for a person" unless uploads.all? { |u| u[:automatic_release] == false && u[:skip_binary_upload] }
  shots = !Dir.glob("screenshots/*/*.{png,jpg,jpeg}").empty?
  raise "Screenshots step does not match fastlane/screenshots" unless uploads.all? { |u| u[:skip_screenshots] == !shots }

  JSON.parse(File.read("rating.json"))
  raise "metadata/copyright.txt is empty" if File.read("metadata/copyright.txt").strip.empty?
  %w[name subtitle description keywords privacy_url support_url].each do |field|
    text = File.read("metadata/en-US/#{field}.txt").strip
    raise "metadata/en-US/#{field}.txt is empty" if text.empty?
  end
  limits = { "name" => 30, "subtitle" => 30, "keywords" => 100, "promotional_text" => 170, "description" => 4000 }
  limits.each do |field, max|
    n = File.read("metadata/en-US/#{field}.txt").strip.length
    raise "metadata/en-US/#{field}.txt has #{n} characters, App Store Connect takes #{max}" if n > max
  end
end
puts "App Store lanes OK"
