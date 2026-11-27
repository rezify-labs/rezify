import { useEffect, useState } from "react";

// A module-level store, so code outside React (the query cache) can raise toasts too.
type Kind = "success" | "error" | "info";
type Item = { id: number; kind: Kind; text: string; leaving?: boolean };
let items: Item[] = [];
let next = 1;
const listeners = new Set<(i: Item[]) => void>();
const emit = () => listeners.forEach((l) => l(items));

function dismiss(id: number) {
  items = items.map((i) => (i.id === id ? { ...i, leaving: true } : i));
  emit();
  setTimeout(() => {
    items = items.filter((i) => i.id !== id);
    emit();
  }, 200);
}

function push(kind: Kind, text: string) {
  const id = next++;
  items = [...items.slice(-3), { id, kind, text }]; // at most four on screen
  emit();
  setTimeout(() => dismiss(id), kind === "error" ? 6000 : 3500);
}

export const toast = {
  success: (text: string) => push("success", text),
  error: (text: string) => push("error", text),
  info: (text: string) => push("info", text),
};

const style: Record<Kind, { ring: string; dot: string; icon: string }> = {
  success: { ring: "ring-pine/30", dot: "bg-pine", icon: "✓" },
  error: { ring: "ring-ember/40", dot: "bg-ember", icon: "!" },
  info: { ring: "ring-ink/20", dot: "bg-ink", icon: "i" },
};

export function Toaster() {
  const [list, setList] = useState(items);
  useEffect(() => {
    listeners.add(setList);
    return () => void listeners.delete(setList);
  }, []);
  return (
    <div aria-live="polite" className="pointer-events-none fixed bottom-4 right-4 z-[60] flex w-[calc(100%-2rem)] max-w-sm flex-col gap-2">
      {list.map((i) => (
        <div
          key={i.id}
          role={i.kind === "error" ? "alert" : "status"}
          className={`pointer-events-auto flex items-start gap-3 rounded-xl border border-white/70 bg-white/85 p-3.5 shadow-xl ring-1 backdrop-blur-xl ${style[i.kind].ring} ${
            i.leaving ? "animate-toast-out" : "animate-toast-in"
          }`}
        >
          <span className={`grid h-6 w-6 shrink-0 place-items-center rounded-full text-xs font-extrabold text-white ${style[i.kind].dot}`}>{style[i.kind].icon}</span>
          <p className="flex-1 text-sm font-semibold text-ink">{i.text}</p>
          <button onClick={() => dismiss(i.id)} aria-label="Dismiss" className="rounded px-1 text-ink/60 hover:text-ink">
            ✕
          </button>
        </div>
      ))}
    </div>
  );
}
