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
  inboxList(view: string, pageSize: number, pageToken: string): Promise<CodegenTypes.UnsafeObject>;
  inboxUpdate(ids: Array<string>, action: string): Promise<number>;
  inboxReadAll(before: string): Promise<number>;
  /** One subscription at a time; a start while listening tells what is known again. */
  inboxListen(): void;
  inboxUnlisten(): void;
  readonly onInboxChange: CodegenTypes.EventEmitter<{ unread: number; externalId: string | null }>;
}

export default TurboModuleRegistry.getEnforcing<Spec>('Rezify');
