Pod::Spec.new do |s|
  s.name          = 'Rezify'
  s.version       = '0.1.1'
  s.summary       = 'Push notifications with a self-hosted Rezify server.'
  s.homepage      = 'https://github.com/rezify-labs/rezify'
  s.license       = { :type => 'Apache-2.0', :file => 'LICENSE' }
  s.author        = 'Rezify'
  s.source        = { :git => 'https://github.com/rezify-labs/rezify.git', :tag => "ios-#{s.version}" }
  s.platform      = :ios, '15.0'
  s.swift_version = '5.9'
  s.source_files  = 'Sources/Rezify/**/*.swift'
  s.resource_bundles = { 'RezifyPrivacy' => ['Sources/Rezify/PrivacyInfo.xcprivacy'] }
  s.pod_target_xcconfig = { 'DEFINES_MODULE' => 'YES' }
end
