import { Globe } from "lucide-react";
import { siApple, siFirebase, siHonor, siHuawei, siOppo, siVivo, siXiaomi, type SimpleIcon } from "simple-icons";

// Brand marks from Simple Icons (CC0), shown only to name the service a card connects.
const icons: Record<string, SimpleIcon> = { fcm: siFirebase, apns: siApple, hms: siHuawei, xiaomi: siXiaomi, oppo: siOppo, vivo: siVivo, honor: siHonor };

// brandColor is the provider's color as hex, for borders and accents.
export function brandColor(id: string): string {
  return icons[id] ? `#${icons[id].hex}` : "#0284c7";
}

export function ProviderLogo({ id, className = "h-6 w-6", mono }: { id: string; className?: string; mono?: boolean }) {
  const icon = icons[id];
  if (!icon) return <Globe className={className} style={mono ? undefined : { color: brandColor(id) }} strokeWidth={1.75} aria-hidden="true" />;
  return (
    <svg viewBox="0 0 24 24" className={className} fill={mono ? "currentColor" : `#${icon.hex}`} aria-hidden="true">
      <path d={icon.path} />
    </svg>
  );
}

export function LogoTile({ id }: { id: string }) {
  const c = brandColor(id);
  return (
    <div
      className="grid h-11 w-11 shrink-0 place-items-center rounded-lg border-[1.5px] bg-white"
      style={{ borderColor: `${c}59`, boxShadow: `0 1px 2px rgb(8 46 39 / 0.06), 0 4px 12px -4px ${c}40` }}
    >
      <ProviderLogo id={id} />
    </div>
  );
}
