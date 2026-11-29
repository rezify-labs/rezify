import { useEffect } from "react";
import { Navigate, Route, Routes, useLocation } from "react-router";
import { Nav } from "./components/Nav";
import { Footer } from "./components/Footer";
import { Backdrop } from "./components/Backdrop";
import Home from "./pages/Home";
import Docs from "./pages/Docs";
import NotFound from "./pages/NotFound";
import { firstDoc } from "./docs";

// Scroll to the top on a new page, or to the #anchor when there is one.
function ScrollManager() {
  const { pathname, hash } = useLocation();
  useEffect(() => {
    if (hash) {
      const el = document.getElementById(decodeURIComponent(hash.slice(1)));
      if (el) {
        el.scrollIntoView();
        return;
      }
    }
    window.scrollTo(0, 0);
  }, [pathname, hash]);
  return null;
}

export default function App() {
  return (
    <div className="relative flex min-h-screen flex-col">
      <Backdrop />
      <ScrollManager />
      <Nav />
      <main className="relative z-10 flex-1">
        <Routes>
          <Route path="/" element={<Home />} />
          <Route path="/docs" element={<Navigate to={`/docs/${firstDoc}`} replace />} />
          <Route path="/docs/:slug" element={<Docs />} />
          <Route path="*" element={<NotFound />} />
        </Routes>
      </main>
      <Footer />
    </div>
  );
}
