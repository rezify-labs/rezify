import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { MutationCache, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter } from "react-router";
import App from "./App";
import { ApiError } from "./api";
import { ErrorBoundary } from "./ui/ErrorPage";
import { toast, Toaster } from "./ui/toast";
import "@fontsource-variable/plus-jakarta-sans";
import "./index.css";

// Expected answers (signed out, no access, not found) are handled by the page; anything
// else on a read goes to the error page, and a failed change raises a toast unless the
// mutation shows its own error.
const handled = (err: unknown) => err instanceof ApiError && [401, 403, 404].includes(err.status);
const queries = new QueryClient({
  defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, throwOnError: (err) => !handled(err) } },
  mutationCache: new MutationCache({
    onError: (err, _v, _c, m) => {
      if (!m.options.onError) toast.error(err.message);
    },
  }),
});

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={queries}>
      <BrowserRouter basename={import.meta.env.BASE_URL.replace(/\/$/, "") || "/"}>
        <ErrorBoundary full onReset={() => window.location.reload()}>
          <App />
        </ErrorBoundary>
        <Toaster />
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>,
);
