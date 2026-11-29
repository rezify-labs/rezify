import { Link } from "react-router";
import { GlassCard, btn } from "../components/Card";

export default function NotFound() {
  return (
    <div className="mx-auto max-w-lg px-5 pt-24">
      <GlassCard className="items-center !p-10 text-center">
        <img src="/mark.svg" alt="" className="h-14 w-14 opacity-80" />
        <h1 className="mt-5 text-2xl font-semibold tracking-tight">This page isn't here</h1>
        <p className="mt-2 text-sm text-ink/70">The link may be old, or the page may have moved.</p>
        <div className="mt-6 flex flex-wrap justify-center gap-2">
          <Link to="/" className={btn.primary}>Go home</Link>
          <Link to="/docs" className={btn.secondary}>Read the docs</Link>
        </div>
      </GlassCard>
    </div>
  );
}
