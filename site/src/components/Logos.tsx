import { Globe, Radio } from "lucide-react";
import { siApple, siFirebase, siHonor, siHuawei, siOppo, siVivo, siXiaomi, type SimpleIcon } from "simple-icons";

// Brand marks from Simple Icons, shown only to name the push service Rezify connects to.
const icons: Record<string, SimpleIcon> = { fcm: siFirebase, apns: siApple, hms: siHuawei, xiaomi: siXiaomi, oppo: siOppo, vivo: siVivo, honor: siHonor };

export const providers: { id: string; name: string; note: string }[] = [
  { id: "fcm", name: "Firebase Cloud Messaging", note: "Android, plus iOS and web through Firebase" },
  { id: "apns", name: "Apple Push Notification service", note: "iPhone and iPad" },
  { id: "webpush", name: "Web Push", note: "Chrome, Firefox, Safari, Edge" },
  { id: "hms", name: "Huawei Push Kit", note: "Huawei phones without Google" },
  { id: "xiaomi", name: "Xiaomi MiPush", note: "Xiaomi, Redmi, POCO" },
  { id: "oppo", name: "OPPO Push", note: "OPPO, OnePlus, realme" },
  { id: "vivo", name: "vivo Push", note: "vivo, iQOO" },
  { id: "honor", name: "Honor Push", note: "Honor phones" },
  { id: "unifiedpush", name: "UnifiedPush", note: "De-Googled Android" },
];

export function ProviderLogo({ id, className = "h-6 w-6", mono }: { id: string; className?: string; mono?: boolean }) {
  const icon = icons[id];
  if (!icon) {
    const Icon = id === "unifiedpush" ? Radio : Globe;
    return <Icon className={className} style={mono ? undefined : { color: "#0284c7" }} strokeWidth={1.75} aria-hidden="true" />;
  }
  return (
    <svg viewBox="0 0 24 24" className={className} fill={mono ? "currentColor" : `#${icon.hex}`} aria-hidden="true">
      <path d={icon.path} />
    </svg>
  );
}
