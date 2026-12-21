import BrandMark from './BrandMark'
import {Icon} from './Icon'

const sections = [
  {title: '工作空间', pages: [
    {id: 'overview', title: '工作总览', icon: 'grid'},
    {id: 'projects', title: '项目空间', icon: 'folder'},
    {id: 'tasks', title: '任务工作台', icon: 'route'},
    {id: 'queue', title: '执行队列', icon: 'clock'},
  ]},
  {title: '审查记录', pages: [
    {id: 'traffic', title: '流量审计', icon: 'activity'},
    {id: 'assets', title: '端点资产', icon: 'globe'},
    {id: 'intelligence', title: '情报库', icon: 'radar'},
    {id: 'guard', title: '护栏审计', icon: 'shield'},
    {id: 'audit', title: '日志审计', icon: 'file'},
  ]},
  {title: '资源管理', pages: [
    {id: 'samples', title: '样本库', icon: 'box'},
    {id: 'devices', title: '设备与模拟器', icon: 'phone'},
    {id: 'store', title: '应用商店', icon: 'shop'},
    {id: 'knowledge', title: '知识库', icon: 'book'},
  ]},
  {title: '系统', pages: [{id: 'settings', title: '设置', icon: 'settings'}]},
] as const

type Destination = typeof sections[number]['pages'][number]
export type Page = Destination['id']
export const navigation = sections.flatMap<Destination>(section => section.pages)

type HeaderProps = {
  page: Page
  workspaceLabel: string
  running: number
  online: 'offline' | 'loading' | 'online'
  dark: boolean
  drawerOpen: boolean
  availableUpdate?: string
  onDrawer: (open: boolean) => void
  onSearch: () => void
  onTheme: () => void
}

export default function WorkbenchHeader({page, workspaceLabel, running, online, dark, drawerOpen, availableUpdate, onDrawer, onSearch, onTheme}: HeaderProps) {
  const active = sections.find(section => section.pages.some(item => item.id === page))!
  const currentTitle = navigation.find(item => item.id === page)!.title
  const connection = {offline: '连接中断', loading: '连接中', online: '系统在线'}[online]

  return <>
    <header className="desk-mast">
      <div className="desk-mast-inner">
        <button type="button" className="desk-menu" aria-label="打开导航" aria-expanded={drawerOpen}
          aria-controls="workspace-navigation" onClick={() => onDrawer(!drawerOpen)}><Icon name="menu"/></button>
        <a className="desk-brand" href="#overview" aria-label="Baiz 工作总览">
          <BrandMark size={42}/><span><strong>Baiz</strong><small>移动应用安全平台</small></span>
        </a>
        <div className="desk-location"><span>{active.title}</span><Icon name="chevron" size={13}/><strong>{currentTitle}</strong></div>
        <div className="desk-tools">
          <button type="button" className="desk-search" aria-label="快速导航" onClick={onSearch}>
            <Icon name="search" size={16}/><span>快速导航</span><kbd>{/Mac|iPhone|iPad/.test(navigator.userAgent) ? '⌘ K' : 'Ctrl K'}</kbd>
          </button>
          {availableUpdate && (
            <a className="desk-update-pill" href="#settings" aria-label={`发现新版本 ${availableUpdate}，前往设置更新`}>
              <i aria-hidden="true"/>新版本 {availableUpdate}
            </a>
          )}
          <span className={'desk-connection ' + online}><i aria-hidden="true"/>{connection}</span>
          <button type="button" className="desk-theme" aria-label={dark ? '切换浅色主题' : '切换深色主题'} onClick={onTheme}>
            <Icon name={dark ? 'sun' : 'moon'} size={18}/>
          </button>
        </div>
      </div>
    </header>
    {drawerOpen && <button className="desk-backdrop" aria-label="关闭导航" tabIndex={-1} onClick={() => onDrawer(false)}/>}
    <aside id="workspace-navigation" className={'desk-index' + (drawerOpen ? ' is-open' : '')}
      role={drawerOpen ? 'dialog' : undefined} aria-modal={drawerOpen || undefined} aria-label={drawerOpen ? '工作台目录' : '工作区'}>
      {drawerOpen && <div className="desk-drawer-title">
        <strong>工作台目录</strong><button type="button" aria-label="收起目录" onClick={() => onDrawer(false)}><Icon name="close" size={20}/></button>
      </div>}
      <a className="desk-workspace" href="#projects" title={workspaceLabel} onClick={() => onDrawer(false)}>
        <Icon name="folder" size={16}/><span>{workspaceLabel}</span><Icon name="chevron" size={13}/>
      </a>
      <nav aria-label="主导航" className="desk-pages">
        {sections.map(section => <div key={section.title} className="desk-page-group">
          <span className="desk-group-label">{section.title}</span>
          {section.pages.map(item => <a key={item.id} href={'#' + item.id} aria-current={page === item.id ? 'page' : undefined}
            onClick={() => onDrawer(false)}>
            <Icon name={item.icon} size={16}/><span>{item.title}</span>
            {item.id === 'tasks' && running > 0 && <small>{running}</small>}
          </a>)}
        </div>)}
      </nav>
    </aside>
  </>
}
