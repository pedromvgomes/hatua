/**
 * The apex, hatua.dev, answers two callers from one origin.
 *
 * `go get hatua.dev/go` resolves a module by fetching its import path over
 * HTTPS and reading a `go-import` meta tag; the module is then cloned from
 * whatever repository that tag names. The import path is baked into every
 * `go.mod` that depends on the module and cannot be changed without breaking
 * them, so this Worker has to keep answering each module path for as long as
 * the module exists. There are two: `hatua.dev/go`, the SDK, and
 * `hatua.dev/runner`.
 *
 * Each tag names a generated mirror rather than the monorepo because Go
 * locates a module by subtracting the import path from the repository root: a
 * module called `hatua.dev/go` has to sit at the root of the repository it is
 * fetched from, and this one lives at source/sdk/go. The runner is the same
 * shape, at source/runner. See source/sdk/go/doc.go.
 *
 * Everything else that reaches the apex is a person, and belongs on the
 * marketing site.
 */

interface GoModule {
  /** The path after the host, without a leading slash: `go` for `hatua.dev/go`. */
  path: string
  /** The generated repository the module is cloned from. */
  mirror: string
  /** One line for the page a person sees. */
  description: string
}

const HOST = 'hatua.dev'
const GITHUB = 'https://github.com/pedromvgomes'

const MODULES: readonly GoModule[] = [
  { path: 'go', mirror: `${GITHUB}/hatua-go`, description: 'The Hatua Go SDK.' },
  { path: 'runner', mirror: `${GITHUB}/hatua-runner`, description: 'The Hatua runner.' },
]

export interface Env {
  /** Origin that everything other than the module path is sent to. */
  MARKETING_ORIGIN: string
}

/**
 * Go asks for the module path with `?go-get=1`, but the tag is served whatever
 * the query says: a person following a link to hatua.dev/go gets a page rather
 * than a blank document, and `go get` gets the same bytes either way.
 *
 * `go-source` is what gives pkg.go.dev its "look up a symbol in the source"
 * links. Without it the documentation renders, but every identifier on it is
 * dead text.
 */
const goImportPage = ({ path, mirror, description }: GoModule) => {
  const modulePath = `${HOST}/${path}`
  return `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <meta name="go-import" content="${modulePath} git ${mirror}" />
    <meta
      name="go-source"
      content="${modulePath} ${mirror} ${mirror}/tree/main{/dir} ${mirror}/blob/main{/dir}/{file}#L{line}"
    />
    <title>${modulePath}</title>
  </head>
  <body>
    <p>${description}</p>
    <pre>go get ${modulePath}</pre>
    <p><a href="https://pkg.go.dev/${modulePath}">Documentation</a></p>
  </body>
</html>
`
}

/**
 * A module path owns its own segment and everything under it. Go resolves a subpackage
 * by asking for the longest path first and shortening until a tag comes back,
 * so `/go/expressions` is asked for before `/go` and has to be answered by the
 * same tag rather than redirected away.
 */
const moduleAt = (pathname: string) =>
  MODULES.find(({ path }) => pathname === `/${path}` || pathname.startsWith(`/${path}/`))

export const respond = (url: URL, env: Env): Response => {
  const module = moduleAt(url.pathname)
  if (module) {
    return new Response(goImportPage(module), {
      headers: {
        'content-type': 'text/html; charset=utf-8',
        'cache-control': 'public, max-age=300',
      },
    })
  }

  // The path is assigned to a URL built from the marketing origin rather than
  // concatenated into one. A request for `//example.com` parsed as a relative
  // URL resolves to that host, which would make the apex an open redirect; the
  // pathname setter cannot change the host.
  const target = new URL(env.MARKETING_ORIGIN)
  target.pathname = url.pathname
  target.search = url.search
  return Response.redirect(target.toString(), 302)
}

export default {
  fetch: (request: Request, env: Env) => respond(new URL(request.url), env),
}
