require "json"
package = JSON.parse(File.read(File.join(__dir__, "package.json")))

Pod::Spec.new do |s|
  s.name          = "RezifyReactNative"
  s.version       = package["version"]
  s.summary       = package["description"]
  s.homepage      = "https://github.com/rezify-labs/rezify"
  s.license       = package["license"]
  s.author        = "Rezify"
  s.source        = { :git => "https://github.com/rezify-labs/rezify.git", :tag => "react-native-#{s.version}" }
  s.platform      = :ios, "15.1"
  s.swift_version = "5.9"
  s.source_files  = "ios/**/*.{h,m,mm,swift}"
  # Kept out of the umbrella header: it includes Objective-C++, which Swift cannot import.
  s.private_header_files = "ios/**/*.h"
  s.pod_target_xcconfig = { "DEFINES_MODULE" => "YES" }
  s.dependency "Rezify", "~> 0.1.0"
  install_modules_dependencies(s)
end
