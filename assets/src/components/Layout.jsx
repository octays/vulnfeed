import Navigation from './Navigation'

const Layout = ({ children }) => {
  return (
    <div className="min-h-screen flex flex-col bg-slate-50">
      <Navigation />
      <div className="flex-grow py-6 sm:py-9">
        <main>
          <div className="max-w-7xl mx-auto px-4 sm:px-6 lg:px-8">
            {children}
          </div>
        </main>
      </div>
      <footer className="border-t border-slate-200/80 bg-white/70">
        <div className="max-w-7xl mx-auto py-5 px-4 sm:px-6 lg:px-8">
          <p className="text-center text-xs text-slate-400">
            VulnFeed · 漏洞情报与影响确认
          </p>
        </div>
      </footer>
    </div>
  )
}

export default Layout
