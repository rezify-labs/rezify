import { Bell, BellRing, Mail, MessageCircle, MessageSquare, Send, Smartphone, Zap, type LucideIcon } from "lucide-react";

// The content area's backdrop: faint line icons of what Rezify sends, and the brand mark
// as a watermark. Fixed, behind everything, never catching clicks.
// A fixed seed, so the pattern is the same on every load: about 48 icons on a jittered
// grid, small to large, at random angles.
const scatter = (() => {
  const icons: LucideIcon[] = [Bell, Send, MessageCircle, Mail, Smartphone, BellRing, Zap, MessageSquare];
  let seed = 7;
  const rand = () => ((seed = (seed * 16807) % 2147483647) - 1) / 2147483646;
  const out: { icon: LucideIcon; x: string; y: string; size: number; rotate: number; opacity: number }[] = [];
  const cols = 8, rows = 6;
  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols; c++) {
      const size = 14 + Math.round(rand() ** 2 * 50); // mostly small, a few large
      out.push({
        icon: icons[Math.floor(rand() * icons.length)],
        x: `${((c + 0.15 + rand() * 0.7) / cols) * 100}%`,
        y: `${((r + 0.15 + rand() * 0.7) / rows) * 100}%`,
        size,
        rotate: Math.round(rand() * 60 - 30),
        opacity: size > 40 ? 0.06 : 0.09,
      });
    }
  }
  return out;
})();

export function Backdrop() {
  return (
    <div aria-hidden="true" className="pointer-events-none fixed inset-y-0 left-64 right-0 z-0 overflow-hidden select-none">
      {scatter.map(({ icon: Icon, x, y, size, rotate, opacity }, i) => (
        <Icon key={i} className="absolute text-pine" style={{ left: x, top: y, width: size, height: size, opacity, transform: `rotate(${rotate}deg)` }} strokeWidth={1.5} />
      ))}
      <img src={`${import.meta.env.BASE_URL}mark.svg`} alt="" className="absolute -bottom-16 -right-10 w-[26rem] max-w-[50vw] opacity-[0.07]" />
    </div>
  );
}
