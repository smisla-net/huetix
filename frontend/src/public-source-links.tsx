import type {Lang} from './locale';

// Both browser entries receive only the fixed URLs, never runtime build data.
const links: Readonly<{source:string;license:string}> | null = import.meta.env.HUETIX_PUBLIC_SOURCE;
const labels = {
 ru:{about:'О программе и лицензии',terms:'Исходный проект © BEpusdt, v03413 и участники. Изменения © 2026–2027, участники Huetix. Вы можете распространять программу по GNU GPLv3. Гарантии отсутствуют в пределах, допускаемых законом. Полный текст лицензии находится в файле LICENSE комплекта исходников.',source:'Исходный код',license:'Лицензия GPLv3'},
 en:{about:'About and license',terms:'Original project © BEpusdt, v03413 and contributors. Changes © 2026–2027 Huetix contributors. You may redistribute this software under GNU GPLv3. There is no warranty to the extent permitted by law. See LICENSE in the source package for the full terms.',source:'Source code',license:'GPLv3 license'},
 'zh-Hans':{about:'关于与许可证',terms:'原项目 © BEpusdt、v03413 及其他贡献者。修改部分 © 2026–2027 Huetix 贡献者。您可以按照 GNU GPLv3 的条款再分发本软件。在法律允许的范围内，本软件不提供任何担保。许可证全文见源码包中的 LICENSE 文件。',source:'源代码',license:'GPLv3 许可证'},
};

export function PublicSourceLinks({lang}:{lang:Lang}) {
 const t = labels[lang];
 return <>
 <details className="huetix-license">
  <summary>{t.about}</summary>
  <p>{t.terms}</p>
 </details>
 {links&&<span className="inline-flex flex-wrap items-center gap-x-3">
  <a className="min-h-8" href={links.source} target="_blank" rel="noopener noreferrer">{t.source}</a>
  <a className="min-h-8" href={links.license} target="_blank" rel="noopener noreferrer">{t.license}</a>
 </span>}
 </>;
}
