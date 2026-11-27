import { Globe } from "lucide-react";
import { siApple, siFirebase, siHonor, siHuawei, siOppo, siVivo, siXiaomi, type SimpleIcon } from "simple-icons";

// Brand marks from Simple Icons (CC0), shown only to name the service a card connects.
const icons: Record<string, SimpleIcon> = { fcm: siFirebase, apns: siApple, hms: siHuawei, xiaomi: siXiaomi, oppo: siOppo, vivo: siVivo, honor: siHonor };

export function ProviderLogo({ id, className = "h-6 w-6", mono }: { id: string; className?: string; mono?: boolean }) {
  const icon = icons[id];
  if (!icon) return <Globe className={`${className} ${mono ? "" : "text-sky-600"}`} strokeWidth={1.75} aria-hidden="true" />;
  return (
    <svg viewBox="0 0 24 24" className={className} fill={mono ? "currentColor" : `#${icon.hex}`} aria-hidden="true">
      <path d={icon.path} />
    </svg>
  );
}

export function LogoTile({ id }: { id: string }) {
  return (
    <div className="grid h-11 w-11 shrink-0 place-items-center rounded-lg border border-ink/10 bg-gradient-to-b from-white to-mist shadow-[0_1px_2px_rgb(8_46_39/0.06)]">
      <ProviderLogo id={id} />
    </div>
  );
}
