import { Navigate, useLocation } from "react-router-dom";

/** Sends an old `/chat` link to its conversation, keeping the query and hash. */
export function ChatRedirect() {
  const { search, hash } = useLocation();
  return <Navigate to={{ pathname: "../conversation", search, hash }} relative="path" replace />;
}
