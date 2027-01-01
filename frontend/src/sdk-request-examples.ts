export type Client='Python'|'TypeScript'|'Go';
export type Mode='v1'|'v2'|'epusdt'|'epay';
export type Operation='read'|'create';

// Server-side examples. confirmProject is a v1 identity probe even for MANUAL v2.
// Python uses the reviewed companion script, as in the private SDK's smoke example.
export function snippet(client:Client,mode:Mode,operation:Operation){
 const manual=mode==='v2',create=operation==='create';
 const name=manual?'ManualFiatClient':'HuetixClient';
 if(client==='Python')return [
  'import os, re, subprocess, sys',
  'from pathlib import Path',
  manual?'from huetix_sdk.manual_fiat import ManualFiatClient':'from huetix_sdk import HuetixClient',
  '',
  'env = os.environ',
  'origin = env["HUETIX_CHECKOUT_ORIGIN"]',
  'token = env["HUETIX_ORDER_TOKEN"]',
  'project = env["HUETIX_EXPECTED_PROJECT"]',
  'ref = env["HUETIX_EXTERNAL_ORDER_ID"]',
  ...(!create?['saved_trade = env["HUETIX_TEST_TRADE_ID"]','if not re.fullmatch(r"[A-Za-z0-9]{18}", saved_trade):','    raise ValueError("trade_id")']:[]),
  'probe = Path(__file__).with_name("check_connection.py")',
  'subprocess.run([sys.executable, "-I", str(probe),',
  '    "--require-project"], check=True, timeout=15)',
  'client = '+name+'(origin, token)',
  ...(create?[
   'issued = client.create_order(external_order_id=ref,',
   manual?'    fiat=env["HUETIX_ORDER_FIAT"],':'    trade_type="usdt.bep20",',
   '    money=env["HUETIX_ORDER_AMOUNT"])',
   'saved_trade = issued.trade_id'
  ]:[]),
  'current = client.get_order(ref)',
  'if current.trade_id != saved_trade or current.created is not None:',
  '    raise ValueError("Invoice mismatch")',
  'print(current.status)'
 ].join('\n');
 if(client==='TypeScript')return [
  'import { HuetixClient'+(manual?', ManualFiatClient':'')+' } from "@huetix/merchant-sdk";',
  '',
  'const origin = process.env.HUETIX_CHECKOUT_ORIGIN!;',
  'const token = process.env.HUETIX_ORDER_TOKEN!;',
  'const project = process.env.HUETIX_EXPECTED_PROJECT!;',
  'const ref = process.env.HUETIX_EXTERNAL_ORDER_ID!;',
  ...(!create?['const savedTrade = process.env.HUETIX_TEST_TRADE_ID;','if (!savedTrade || !/^[A-Za-z0-9]{18}$/.test(savedTrade)) {','  throw new Error("trade_id");','}']:[]),
  'const probe = new HuetixClient(origin, token);',
  'await probe.confirmProject(project);',
  'const client = '+(manual?'new ManualFiatClient(origin, token)':'probe')+';',
  ...(create?[
   'const issued = await client.createOrder({',
   '  externalOrderId: ref,',
   manual?'  fiat: process.env.HUETIX_ORDER_FIAT!,':'  tradeType: "usdt.bep20",',
   '  money: process.env.HUETIX_ORDER_AMOUNT!',
   '});',
   'const savedTrade = issued.tradeId;'
  ]:[]),
  'const current = await client.getOrder(ref);',
  'if (current.tradeId !== savedTrade || current.created !== null) {',
  '  throw new Error("Invoice mismatch");',
  '}',
  'console.log(current.status);'
 ].join('\n');
 return goProgram(manual,create);
}

// ConfirmProject is defined on the v1 client. The manual client shares its
// origin and project token and operates only after that check has succeeded.
function goProgram(manual:boolean,create:boolean){
 const probe=manual?'probe':'client';
 const readInput=create?'':`
	savedTrade := os.Getenv("HUETIX_TEST_TRADE_ID")
	validID := regexp.MustCompile("^[A-Za-z0-9]{18}$")
	if !validID.MatchString(savedTrade) {
		log.Fatal("Invalid saved trade_id")
	}
`;
 const manualClient=manual?`
	client, err := merchant.NewManualFiatClient(origin, token)
	if err != nil {
		log.Fatal(err)
	}
`:'';
 const issue=create?`
	issued, err := client.CreateOrder(ctx, merchant.${manual?'ManualFiatCreateInput':'CreateOrderInput'}{
		ExternalOrderID: ref,
		${manual?'Fiat:            os.Getenv("HUETIX_ORDER_FIAT")':'TradeType:       "usdt.bep20"'},
		Money:           os.Getenv("HUETIX_ORDER_AMOUNT"),
	})
	if err != nil {
		log.Fatal(err)
	}
	savedTrade := issued.TradeID
`:'';
 return `package main

import (
	"context"
	"fmt"
	"log"
	"os"${create?'':'\n\t"regexp"'}

	"github.com/smisla-net/huetix/sdk/go"
)

func main() {
	ctx := context.Background()
	origin := os.Getenv("HUETIX_CHECKOUT_ORIGIN")
	token := os.Getenv("HUETIX_ORDER_TOKEN")
	project := os.Getenv("HUETIX_EXPECTED_PROJECT")
	ref := os.Getenv("HUETIX_EXTERNAL_ORDER_ID")
${readInput}
	${probe}, err := merchant.NewClient(origin, token)
	if err != nil {
		log.Fatal(err)
	}
	if err := ${probe}.ConfirmProject(ctx, project); err != nil {
		log.Fatal(err)
	}
${manualClient}${issue}
	current, err := client.GetOrder(ctx, ref)
	if err != nil {
		log.Fatal(err)
	}
	if current.TradeID != savedTrade || current.Created != nil {
		log.Fatal("Invoice mismatch")
	}
	fmt.Println(current.Status)
}
`;
}
