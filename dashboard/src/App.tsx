import { useQuery } from "@tanstack/react-query";
import { Navigate, Route, Routes } from "react-router";
import { ApiError, getMe } from "./api";
import Login from "./pages/Login";
import Shell from "./Shell";
import Overview from "./pages/Overview";
import Soon from "./pages/Soon";
import Setup from "./pages/Setup";
import Keys from "./pages/Keys";
import Templates from "./pages/Templates";
import TemplateEditor from "./pages/TemplateEditor";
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
  return (
    <Routes>
      <Route path="/login" element={user ? <Navigate to="/" replace /> : <Login />} />
      <Route element={user ? <Shell me={user} /> : <Navigate to="/login" replace />}>
        <Route index element={user ? <Overview me={user} /> : null} />
        <Route path="setup" element={<Setup />} />
        <Route path="keys" element={<Keys />} />
        <Route path="templates" element={<Templates />} />
        <Route path="templates/:key" element={<TemplateEditor />} />
        <Route path="*" element={<Soon />} />
      </Route>
    </Routes>
  );
}
