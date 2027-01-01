import {BookOpen, Github, Globe, PanelsTopLeft} from 'lucide-react';
import {PublicSourceLinks} from './public-source-links';
import type {Lang} from './locale';
import {Badge} from './registry/ui/badge';

const github = 'https://github.com/smisla-net/huetix';
const external = {target:'_blank', rel:'noopener noreferrer'} as const;
const copy = {
 ru:{beta:'Бета',notice:'Huetix проходит бета-тестирование. Опыт работы с реальными магазинами пока ограничен. Возможны ошибки.',site:'О проекте',docs:'Справка',demo:'Демо',links:'Ссылки Huetix',folder:'ru/'},
 en:{beta:'Beta',notice:'Huetix is in beta. Testing with live stores is still limited, so you may encounter bugs.',site:'About',docs:'Docs',demo:'Demo',links:'Huetix links',folder:''},
 'zh-Hans':{beta:'测试版',notice:'Huetix 仍处于测试阶段，在真实商店中的验证有限，可能存在问题。',site:'项目介绍',docs:'文档',demo:'演示',links:'Huetix 链接',folder:'zh/'},
};

export function BetaTag({lang}:{lang:Lang}) {
 const t = copy[lang];
 return <Badge size="sm" variant="info" className="product-beta" title={t.notice}>{t.beta}</Badge>;
}

export function ProjectCode() {
 return <a className="project-code" href={github} {...external} title="Huetix · GitHub" aria-label="Huetix · GitHub"><Github size={17} aria-hidden="true"/></a>;
}

export function ProductLinks({lang,guest=false}:{lang:Lang,guest?:boolean}) {
 const t = copy[lang];
 return <div className="product-info">
  <p>{t.notice}</p>
  <nav className="product-links" aria-label={t.links}>
   <a {...external} href="https://smisla.net/huetix/"><Globe/>{t.site}</a>
   <a {...external} href={github}><Github/>GitHub</a>
   <a {...external} href={'https://docs.huetix.smisla.net/'+t.folder}><BookOpen/>{t.docs}</a>
   {!guest&&<a {...external} href="https://demo.huetix.smisla.net/"><PanelsTopLeft/>{t.demo}</a>}
   <PublicSourceLinks lang={lang}/>
  </nav>
 </div>;
}
