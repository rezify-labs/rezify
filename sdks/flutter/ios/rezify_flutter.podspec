Pod::Spec.new do |s|
  s.name             = 'rezify_flutter'
  s.version          = '0.1.0'
  s.summary          = 'Flutter plugin for Rezify push notifications.'
  s.homepage         = 'https://github.com/rezify-labs/rezify'
  s.license          = { :type => 'Apache-2.0', :file => '../LICENSE' }
  s.author           = 'Rezify'
  s.source           = { :path => '.' }
  s.source_files     = 'Classes/**/*.swift'
  s.dependency 'Flutter'
  s.dependency 'Rezify', '~> 0.1.0'
  s.platform         = :ios, '15.0'
  s.swift_version    = '5.9'
  s.pod_target_xcconfig = { 'DEFINES_MODULE' => 'YES' }
end
