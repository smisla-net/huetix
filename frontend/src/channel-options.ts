export type ChannelOptions={
 topic?:string;locale?:string;delay?:number;paused?:boolean;links?:boolean;
 down?:boolean;partial?:boolean;restored?:boolean;recipients?:string[];
 enabled:boolean;created:boolean;paid:boolean;chat:string;token?:string;commands:boolean;
};

function effectiveChannel(value:ChannelOptions){
 return {
  chat:value.chat,
  topic:value.topic??'',
  locale:value.locale||'ru',
  delay:value.delay??0,
  paused:value.paused??false,
  links:value.links??false,
  down:value.down??false,
  partial:value.partial??false,
  restored:value.restored??false,
  created:value.created,
  paid:value.paid,
  commands:value.commands,
  recipients:value.recipients??[],
 };
}

// Saving an existing channel advances its revision and may send Telegram
// tests. The wire omits defaults, while editing can leave explicit defaults.
export function channelChanged(draft:ChannelOptions,saved:ChannelOptions){
 if(draft.enabled!==saved.enabled)return true;
 if(!draft.enabled)return false;
 return !!draft.token||JSON.stringify(effectiveChannel(draft))!==JSON.stringify(effectiveChannel(saved));
}
