Pod::Spec.new do |s|
  s.name          = 'RezifyNotificationService'
  s.version       = '0.1.0'
  s.summary       = 'Shows the image of a Rezify push, for a Notification Service Extension.'
  s.homepage      = 'https://github.com/rezify-labs/rezify'
  s.license       = { :type => 'Apache-2.0', :file => 'LICENSE' }
  s.author        = 'Rezify'
  s.source        = { :git => 'https://github.com/rezify-labs/rezify.git', :tag => "ios-#{s.version}" }
  s.platform      = :ios, '15.0'
  s.swift_version = '5.9'
  s.source_files  = 'Sources/RezifyNotificationService/**/*.swift'
  s.pod_target_xcconfig = { 'DEFINES_MODULE' => 'YES', 'APPLICATION_EXTENSION_API_ONLY' => 'YES' }
end
