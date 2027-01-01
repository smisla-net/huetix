import {flagRegion} from './rate-fiat-flags';
import './fiat-mark.css';

const flags=import.meta.glob<string>('./assets/rate-fiat-flags/*.svg',{eager:true,query:'?url',import:'default'});

export function RateFiatMark({code}:{code:string}){
 const source=flags['./assets/rate-fiat-flags/'+flagRegion[code]+'.svg'];
 if(!source)return null;
 return <img className="overview-fiat-mark" data-fiat={code} width={24} height={24}
   src={source} alt="" draggable={false}/>;
}
