import { Bell, BellRing, Mail, MessageCircle, MessageSquare, Send, Smartphone, Zap, type LucideIcon } from "lucide-react";

// The content area's backdrop: faint line icons of what Rezify sends, and the brand mark
// as a watermark. Fixed, behind everything, never catching clicks.
const scatter: { icon: LucideIcon; x: string; y: string; size: number; rotate: number }[] = [
  { icon: Bell, x: "8%", y: "18%", size: 34, rotate: -12 },
  { icon: Send, x: "30%", y: "8%", size: 26, rotate: 18 },
  { icon: MessageCircle, x: "52%", y: "26%", size: 30, rotate: -6 },
  { icon: Mail, x: "78%", y: "12%", size: 28, rotate: 10 },
  { icon: Smartphone, x: "92%", y: "38%", size: 32, rotate: -14 },
  { icon: BellRing, x: "18%", y: "52%", size: 28, rotate: 14 },
  { icon: Zap, x: "42%", y: "64%", size: 24, rotate: -20 },
  { icon: MessageSquare, x: "66%", y: "56%", size: 30, rotate: 8 },
  { icon: Send, x: "6%", y: "84%", size: 30, rotate: -24 },
  { icon: Bell, x: "34%", y: "90%", size: 26, rotate: 20 },
  { icon: Mail, x: "58%", y: "86%", size: 24, rotate: -8 },
];

export function Backdrop() {
  return (
    <div aria-hidden="true" className="pointer-events-none fixed inset-y-0 left-64 right-0 z-0 overflow-hidden select-none">
      {scatter.map(({ icon: Icon, x, y, size, rotate }, i) => (
        <Icon key={i} className="absolute text-pine/[0.07]" style={{ left: x, top: y, width: size, height: size, transform: `rotate(${rotate}deg)` }} strokeWidth={1.5} />
      ))}
      <img src="/mark.svg" alt="" className="absolute -bottom-16 -right-10 w-[26rem] max-w-[50vw] opacity-[0.07]" />
    </div>
  );
}
