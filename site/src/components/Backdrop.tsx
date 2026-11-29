import { Bell, BellRing, Mail, MessageCircle, MessageSquare, Send, Smartphone, Zap, type LucideIcon } from "lucide-react";

// The dashboard's backdrop: faint line icons of what Rezify sends and the brand mark as a
// watermark. Fixed, behind everything, never catching clicks. A fixed seed keeps the
// pattern the same on every load.
const scatter = (() => {
  const icons: LucideIcon[] = [Bell, Send, MessageCircle, Mail, Smartphone, BellRing, Zap, MessageSquare];
  let seed = 11;
  const rand = () => ((seed = (seed * 16807) % 2147483647) - 1) / 2147483646;
  const out: { icon: LucideIcon; x: string; y: string; size: number; rotate: number; opacity: number }[] = [];
  const cols = 8, rows = 6;
  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols; c++) {
      const size = 14 + Math.round(rand() ** 2 * 50);
      out.push({
        icon: icons[Math.floor(rand() * icons.length)],
        x: `${((c + 0.15 + rand() * 0.7) / cols) * 100}%`,
        y: `${((r + 0.15 + rand() * 0.7) / rows) * 100}%`,
        size,
        rotate: Math.round(rand() * 60 - 30),
        opacity: size > 40 ? 0.05 : 0.08,
      });
    }
  }
  return out;
})();

export function Backdrop() {
  return (
    <div aria-hidden="true" className="pointer-events-none fixed inset-0 z-0 overflow-hidden select-none">
      {scatter.map(({ icon: Icon, x, y, size, rotate, opacity }, i) => (
        <Icon key={i} className="absolute text-pine" style={{ left: x, top: y, width: size, height: size, opacity, transform: `rotate(${rotate}deg)` }} strokeWidth={1.5} />
      ))}
      <img src="/mark.svg" alt="" className="absolute -bottom-16 -right-10 w-[26rem] max-w-[60vw] opacity-[0.06]" />
    </div>
  );
}
