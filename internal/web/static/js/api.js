// Every dashboard request goes through callAPI/callAPIJSON, so this is the
// one place to attach the custom header the server requires on every
// request (see server.go's requireCustomHeader) — browsers can't send a
// custom header cross-origin without a CORS preflight, and this server
// never answers one, so a page in another tab can no longer trigger e.g.
// stop-VM via a blind cross-origin fetch/CSRF.
export function withCSRFGuard(options) {
  return { ...options, headers: { ...(options && options.headers), "X-Dockerhv-Request": "1" } };
}

// The dashboard's own periodic refresh: in service mode it must not count
// as the user being active, or an open tab would keep its session forever.
export const POLL = { headers: { "X-Dockerhv-Poll": "1" } };

// Service mode: an expired or missing session sends the user to the login
// page instead of every request failing on its own.
function checkLogin(res) {
  if (res.status === 401) {
    location.href = "/login";
    throw new Error("login required");
  }
}

export async function callAPI(path, options) {
  const res = await fetch(path, withCSRFGuard(options));
  checkLogin(res);
  if (!res.ok) {
    const text = await res.text();
    throw new Error(text || `HTTP ${res.status}`);
  }
}

export async function callAPIJSON(path, options) {
  const res = await fetch(path, withCSRFGuard(options));
  checkLogin(res);
  if (!res.ok) {
    const text = await res.text();
    throw new Error(text || `HTTP ${res.status}`);
  }
  return res.json();
}

export async function callAPIText(path, options) {
  const res = await fetch(path, withCSRFGuard(options));
  checkLogin(res);
  if (!res.ok) {
    const text = await res.text();
    throw new Error(text || `HTTP ${res.status}`);
  }
  return res.text();
}
