import { TurboModuleRegistry } from 'react-native';
import type { TurboModule, CodegenTypes } from 'react-native';

// React Native's codegen reads this file: the native classes implement this interface.
export interface Spec extends TurboModule {
  start(appKey: string, baseUrl: string): Promise<void>;
  login(externalId: string, hash: string): Promise<void>;
  logout(): Promise<void>;
  requestPermission(): Promise<boolean>;
  getPreferences(): Promise<CodegenTypes.UnsafeObject>;
  setPreferences(
    preferences: Array<CodegenTypes.UnsafeObject>,
    quietHours: CodegenTypes.UnsafeObject | null,
    clearQuietHours: boolean,
  ): Promise<void>;
  batteryGuidance(): Promise<CodegenTypes.UnsafeObject | null>;
  openBatterySettings(): Promise<boolean>;
}

export default TurboModuleRegistry.getEnforcing<Spec>('Rezify');
