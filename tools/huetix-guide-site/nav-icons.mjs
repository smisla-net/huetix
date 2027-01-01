export const iconNames = {
  overview: 'BookOpen', install: 'Download', start: 'ArrowRight', demo: 'Play',
  project: 'Store', networks: 'Network', orders: 'ReceiptText', staff: 'Users',
  support: 'MessagesSquare', telegram: 'Send', reports: 'ChartNoAxesCombined',
  diagnostics: 'Activity', backup: 'DatabaseBackup', api: 'Terminal', sdk: 'Package',
  delivery: 'Webhook', architecture: 'Workflow', faq: 'CircleHelp',
};

export const resourceIcons = {globe: 'Globe', github: 'Github', play: 'Play', book: 'BookOpen'};
export const sprites = [...new Set([
  'ChevronRight', 'ArrowLeft', 'Pencil', 'List', 'MessageCircle', 'Menu',
  'ArrowUpRight', 'Link', ...Object.values(iconNames), ...Object.values(resourceIcons),
])];
