import { useQuery } from "@tanstack/react-query";
import { Navigate, Route, Routes } from "react-router";
import { ApiError, getMe, logout } from "./api";
import { t } from "./i18n";
import Login from "./pages/Login";
import Shell from "./Shell";
import Overview from "./pages/Overview";
import Soon from "./pages/Soon";
import Setup from "./pages/Setup";
import Keys from "./pages/Keys";
import Templates from "./pages/Templates";
import Subscribers from "./pages/Subscribers";
import Send from "./pages/Send";
import Notifications from "./pages/Notifications";
import TemplateEditor from "./pages/TemplateEditor";
import Webhooks from "./pages/Webhooks";
import WebhookDetail from "./pages/WebhookDetail";
import Members from "./pages/Members";
import Account from "./pages/Account";
import { PageSkeleton } from "./ui/Skeleton";

export default function App() {
  const me = useQuery({ queryKey: ["me"], queryFn: getMe });
  if (me.isPending) {
    return <PageSkeleton />;
  }
  const user = me.isSuccess ? me.data : null;
  if (me.isError && !(me.error instanceof ApiError && me.error.status === 401)) {
    throw me.error; // the global error page
  }
  if (user?.totpEnrollmentRequired) {
    // The install requires TOTP: nothing else answers until it is set up.
    return (
      <div className="mx-auto max-w-3xl p-6">
        <Account me={user} />
        <SignOut />
      </div>
    );
  }
  return (
    <Routes>
      <Route path="/login" element={user ? <Navigate to="/" replace /> : <Login />} />
      <Route element={user ? <Shell me={user} /> : <Navigate to="/login" replace />}>
        <Route index element={user ? <Overview me={user} /> : null} />
        <Route path="setup" element={<Setup />} />
        <Route path="keys" element={<Keys />} />
        <Route path="templates" element={<Templates />} />
        <Route path="subscribers" element={<Subscribers />} />
        <Route path="send" element={<Send />} />
        <Route path="notifications" element={<Notifications />} />
        <Route path="templates/:key" element={<TemplateEditor />} />
        <Route path="webhooks" element={<Webhooks />} />
        <Route path="webhooks/:id" element={<WebhookDetail />} />
        <Route path="members" element={<Members />} />
        <Route path="account" element={user ? <Account me={user} /> : null} />
        <Route path="*" element={<Soon />} />
      </Route>
    </Routes>
  );
}

function SignOut() {
  return (
    <button
      onClick={async () => {
        await logout();
        window.location.assign(`${import.meta.env.BASE_URL}login`);
      }}
      className="mt-6 text-sm font-semibold text-pine hover:underline"
    >
      {t("shell.signOut")}
    </button>
  );
}
